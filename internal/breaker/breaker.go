// Package breaker stops prism sending inference once the gateway has
// refused enough of it to cost real quota.
//
// The cluster's LLM gateway reserves a request's max_tokens from the
// tenant's output quota before it calls the provider, and keeps the
// reservation when the provider fails the request: a 400 for a field the
// provider rejects, or a 529, costs as much as a full-length answer. A
// client whose every request is refused, or one that retries a failing
// request, spends the tenant's day without producing anything; on
// 2026-12-18 an automated job spent 4.3M of a 5M daily quota on refusals
// in ten minutes. The Breaker adds up what refused requests asked for and,
// past a limit within a window, opens: from then on prism answers every
// inference request itself, saying why, until someone resets it (`prism
// breaker reset`) or the daemon restarts, which an upgrade does.
package breaker

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

// DefaultLimit is the output tokens refused requests may ask for within
// Window before the breaker opens: a tenth of a 5M daily quota. A failed
// request is counted at its max_tokens, so this is about 30 refusals at
// 16k, or 8 at Claude Code's 64k. Claude Code's first request in a
// forward-proxy session is refused once on purpose (the `thread` field,
// docs/dev/gateway.md), so the limit leaves room for several sessions
// starting together.
const DefaultLimit = 500_000

// Window is how far back refusals count.
const Window = 10 * time.Minute

// unknownCost is what a refused request without a max_tokens field is
// counted at.
const unknownCost = 4096

// ControlHeader must be present on the reset request, as on the beam
// controls: a custom header forces a CORS preflight prism never answers,
// so a web page can't reset the breaker.
const ControlHeader = "X-Prism-Control"

// ControlPath is where the router mounts Handler.
const ControlPath = "/_prism/breaker"

// HealthHeader carries the open breaker's reason on /_prism/health
// replies, so `prism status --json` learns it from the request it makes
// anyway.
const HealthHeader = "X-Prism-Breaker"

// State is the breaker's state, for status and the control endpoint.
type State struct {
	Open bool `json:"open"`
	// Since is when it opened.
	Since time.Time `json:"since,omitzero"`
	// Refused and Tokens are the refusals within the window, and what
	// they asked for, when it opened (or now, when closed).
	Refused int   `json:"refused"`
	Tokens  int64 `json:"tokens"`
	Limit   int64 `json:"limit"`
	// LastError is the most recent refusal: its status and message.
	LastError string `json:"last_error,omitempty"`
}

// Reason is the state in a sentence: why prism is refusing inference.
func (s State) Reason() string {
	if !s.Open {
		return ""
	}
	return fmt.Sprintf("prism stopped sending inference at %s: the gateway refused %d requests within %s, "+
		"and it charges a refused request its max_tokens against the tenant's output quota (%s tokens here, over the %s limit). "+
		"The last refusal was %s. Fix the cause, then run `prism breaker reset`.",
		s.Since.Local().Format("15:04"), s.Refused, Window, compact(s.Tokens), compact(s.Limit), s.LastError)
}

func compact(n int64) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1e6)
	case n >= 1000:
		return fmt.Sprintf("%.0fk", float64(n)/1e3)
	}
	return fmt.Sprint(n)
}

type refusal struct {
	at   time.Time
	cost int64
}

// Breaker is an http.RoundTripper over the egress switch.
type Breaker struct {
	Base http.RoundTripper
	// Limit returns the current limit: zero means DefaultLimit, negative
	// means off. Nil means DefaultLimit.
	Limit func() int64
	// OnOpen is called, once, when the breaker opens.
	OnOpen func(State)
	// Now is time.Now, replaceable in tests.
	Now func() time.Time

	mu       sync.Mutex
	refusals []refusal
	last     string
	open     *State
}

func (b *Breaker) now() time.Time {
	if b.Now != nil {
		return b.Now()
	}
	return time.Now()
}

func (b *Breaker) limit() int64 {
	if b.Limit == nil {
		return DefaultLimit
	}
	if l := b.Limit(); l != 0 {
		return l
	}
	return DefaultLimit
}

// State reports the breaker's state.
func (b *Breaker) State() State {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.open != nil {
		return *b.open
	}
	b.prune()
	s := State{Limit: b.limit(), Refused: len(b.refusals), LastError: b.last}
	for _, r := range b.refusals {
		s.Tokens += r.cost
	}
	return s
}

// Reset closes the breaker and forgets the refusals it counted.
func (b *Breaker) Reset() (was State) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.open != nil {
		was = *b.open
	}
	b.open, b.refusals, b.last = nil, nil, ""
	return was
}

func (b *Breaker) prune() {
	cutoff := b.now().Add(-Window)
	i := 0
	for i < len(b.refusals) && b.refusals[i].at.Before(cutoff) {
		i++
	}
	b.refusals = b.refusals[i:]
}

// record counts one refusal and reports the state if it opened the
// breaker.
func (b *Breaker) record(cost int64, lastError string) (opened *State) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.last = lastError
	if b.open != nil {
		return nil
	}
	b.refusals = append(b.refusals, refusal{at: b.now(), cost: cost})
	b.prune()
	limit := b.limit()
	if limit < 0 {
		return nil
	}
	var total int64
	for _, r := range b.refusals {
		total += r.cost
	}
	if total < limit {
		return nil
	}
	b.open = &State{Open: true, Since: b.now(), Refused: len(b.refusals), Tokens: total, Limit: limit, LastError: lastError}
	s := *b.open
	return &s
}

// inference reports whether req asks a model for something: what the
// gateway charges for, and what an open breaker stops.
func inference(req *http.Request) bool {
	return req.Method == http.MethodPost && strings.HasPrefix(req.URL.Path, "/v1/")
}

// counted reports whether a reply with this status is a refusal the
// gateway may have charged. Not: the quota's own 429, which is refused
// before anything is reserved; a login or permission problem (401, 403),
// which never reaches a model; a missing route (404); a client that went
// away (499).
func counted(status int) bool {
	if status < 400 {
		return false
	}
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusTooManyRequests, 499:
		return false
	}
	return true
}

// modelRefused reports Teleport's refusal of a model the cluster doesn't
// serve, which it makes before it reserves anything (core
// lib/srv/app/llm/{anthropic,openai}, NewRequest), so it costs nothing.
// Counting it stopped inference for every session: Claude Code 2.1.356
// defaults to a newer Opus than some clusters serve and asks for it, at
// 128k, four times in its first turn.
func modelRefused(status int, msg string) bool {
	return status == http.StatusBadRequest && strings.HasPrefix(msg, `requested model "`) &&
		strings.Contains(msg, `" is not supported`)
}

// RoundTrip implements http.RoundTripper.
func (b *Breaker) RoundTrip(req *http.Request) (*http.Response, error) {
	if !inference(req) {
		return b.Base.RoundTrip(req)
	}
	if s := b.State(); s.Open {
		if req.Body != nil {
			_ = req.Body.Close() // a RoundTripper closes it, even unsent
		}
		return reply(req, s), nil
	}
	// Keep the body: what it asked for is only worth reading if it's
	// refused, and by then it has been sent.
	var body []byte
	if req.Body != nil {
		var err error
		body, err = io.ReadAll(req.Body)
		_ = req.Body.Close()
		if err != nil {
			return nil, err
		}
		req = req.Clone(req.Context())
		req.Body = io.NopCloser(bytes.NewReader(body))
		req.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(body)), nil }
	}
	resp, err := b.Base.RoundTrip(req)
	if err != nil || !counted(resp.StatusCode) {
		return resp, err
	}
	// Error replies are short; anything past this is passed on unread.
	head, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	resp.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(head), resp.Body), resp.Body}
	msg := errorMessage(head)
	if strings.HasPrefix(msg, "prism:") {
		return resp, nil // prism's own answer, such as a beam refusal: nothing reached the gateway
	}
	if modelRefused(resp.StatusCode, msg) {
		return resp, nil
	}
	last := fmt.Sprintf("%d %s", resp.StatusCode, msg)
	if opened := b.record(cost(body), last); opened != nil && b.OnOpen != nil {
		b.OnOpen(*opened)
	}
	return resp, nil
}

// cost is what a request asked for: max_tokens (Anthropic, chat
// completions), max_output_tokens (Responses) or max_completion_tokens.
func cost(body []byte) int64 {
	var r struct {
		MaxTokens           *int64 `json:"max_tokens"`
		MaxOutputTokens     *int64 `json:"max_output_tokens"`
		MaxCompletionTokens *int64 `json:"max_completion_tokens"`
	}
	if json.Unmarshal(body, &r) != nil {
		return unknownCost
	}
	for _, v := range []*int64{r.MaxTokens, r.MaxOutputTokens, r.MaxCompletionTokens} {
		if v != nil && *v > 0 {
			return *v
		}
	}
	return unknownCost
}

// errorMessage is the error.message of an Anthropic or OpenAI error, or
// the start of the body.
func errorMessage(body []byte) string {
	var e struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	msg := ""
	if json.Unmarshal(body, &e) == nil {
		msg = e.Error.Message
	}
	if msg == "" {
		msg = string(body)
	}
	msg = strings.Join(strings.Fields(msg), " ")
	if len(msg) > 300 {
		msg = msg[:300] + "…"
	}
	if msg == "" {
		msg = "(no body)"
	}
	return msg
}

// reply answers a request itself while the breaker is open: a 403, as
// the gateway answers a refusal, in the error shape of the API it was
// for, so the client shows the message. Not a 5xx, which Claude Code
// retries and calls "a server-side issue, usually temporary".
func reply(req *http.Request, s State) *http.Response {
	var body []byte
	if strings.HasPrefix(req.URL.Path, "/v1/messages") {
		body, _ = json.Marshal(map[string]any{
			"type":  "error",
			"error": map[string]string{"type": "permission_error", "code": "prism_breaker_open", "message": s.Reason()},
		})
	} else {
		body, _ = json.Marshal(map[string]any{
			"error": map[string]any{"message": s.Reason(), "type": "permission_error", "code": "prism_breaker_open"},
		})
	}
	return &http.Response{
		Status:        "403 Forbidden",
		StatusCode:    http.StatusForbidden,
		Proto:         "HTTP/1.1",
		ProtoMajor:    1,
		ProtoMinor:    1,
		Header:        http.Header{"Content-Type": {"application/json"}},
		Body:          io.NopCloser(bytes.NewReader(body)),
		ContentLength: int64(len(body)),
		Request:       req,
	}
}

// Handler serves the breaker's controls:
//
//	GET  /_prism/breaker        its State
//	POST /_prism/breaker/reset  close it (needs ControlHeader); answers
//	                            the State it was in
func (b *Breaker) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		action := strings.TrimPrefix(strings.TrimPrefix(r.URL.Path, ControlPath), "/")
		switch {
		case action == "" && r.Method == http.MethodGet:
			writeJSON(w, http.StatusOK, b.State())
		case action == "reset" && r.Method == http.MethodPost:
			if r.Header.Get(ControlHeader) == "" {
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "missing " + ControlHeader + " header"})
				return
			}
			writeJSON(w, http.StatusOK, b.Reset())
		case action == "" || action == "reset":
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "GET " + ControlPath + " or POST " + ControlPath + "/reset"})
		default:
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "unknown action " + action})
		}
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
