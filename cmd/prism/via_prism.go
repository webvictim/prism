package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/webvictim/prism/internal/chatcompat"
	"github.com/webvictim/prism/internal/config"
	"github.com/webvictim/prism/internal/egress"
	"github.com/webvictim/prism/internal/router"
	"github.com/webvictim/prism/internal/state"
	"github.com/webvictim/prism/internal/tshwrap"
)

// `prism setup opencode` and `prism setup pi` add a "<model> via prism"
// entry for every model the cluster serves — the list `prism models`
// prints — under providers of prism's own, so a tool's built-in providers
// are left alone. There is one provider per wire API, because that is
// what a tool's provider definition picks:
//
//   - the anthropic app's models speak the Messages API;
//   - the openai app's models speak the Responses API, except those the
//     gateway serves only on /v1/chat/completions (Kimi, GLM).
//
// Nothing in the list says which OpenAI model is which, and prism keeps
// no per-model knowledge, so each one's route is asked of the gateway
// once — see probeOpenAIRoute — and is then remembered by the provider
// the entry sits under.
const (
	routeMessages  = "messages"
	routeResponses = "responses"
	routeChat      = "chat"
)

// viaPrismProvider is one of the providers prism adds to a tool's config.
type viaPrismProvider struct {
	ID    string // the provider key in the tool's config
	Name  string // the provider's display name
	Route string
}

var viaPrismProviders = []viaPrismProvider{
	{"prism-anthropic", "Anthropic via prism", routeMessages},
	{"prism-openai", "OpenAI via prism", routeResponses},
	{"prism-openai-chat", "OpenAI chat/completions via prism", routeChat},
}

// viaPrismProviderFor is the provider prism files route's models under.
func viaPrismProviderFor(route string) viaPrismProvider {
	for _, p := range viaPrismProviders {
		if p.Route == route {
			return p
		}
	}
	panic("unknown route " + route)
}

// viaPrismRouteOf maps a provider id back to its route, for reading which
// route an existing entry was given.
func viaPrismRouteOf(providerID string) (string, bool) {
	for _, p := range viaPrismProviders {
		if p.ID == providerID {
			return p.Route, true
		}
	}
	return "", false
}

func viaPrismModelName(model string) string { return model + " via prism" }

// viaPrismSource is what the config writers need: the cluster's model
// names, and a way to learn an OpenAI model's route and, for a
// chat/completions-only model, which thinking levels it has.
type viaPrismSource struct {
	Anthropic []string
	OpenAI    []string
	Probe     func(model string) (string, error)
	// Thinking reports which of piThinkingLevels make a
	// chat/completions-only model think. Nil means don't ask.
	Thinking func(model string) (map[string]bool, error)
	Warn     io.Writer
}

// newViaPrismSource lists the models of the cluster's two LLM apps, by the
// names `prism models` shows (provider-name aliases folded away).
func newViaPrismSource(apps []tshwrap.App, port int, warn io.Writer) viaPrismSource {
	s := viaPrismSource{Warn: warn, Probe: func(model string) (string, error) {
		return probeOpenAIRoute(port, model)
	}, Thinking: func(model string) (map[string]bool, error) {
		return probeChatThinking(port, model)
	}}
	for _, a := range llmApps(apps) {
		var names []string
		for _, row := range modelRows(a.Models) {
			names = append(names, row.name)
		}
		switch a.Name {
		case router.AnthropicAppName:
			s.Anthropic = names
		case router.OpenAIAppName:
			s.OpenAI = names
		}
	}
	return s
}

func (s viaPrismSource) empty() bool { return len(s.Anthropic) == 0 && len(s.OpenAI) == 0 }

// place returns the route for every listed model: known says where the
// tool's config already has a model, and only the OpenAI models it
// doesn't cover are probed. A model whose probe fails is left out, with a
// warning, rather than guessed at — a wrong guess would be remembered.
//
// With again (--overwrite) the known OpenAI models are asked about too,
// which is how one filed under the wrong route gets out of it. One that
// can't be asked keeps the route it had.
func (s viaPrismSource) place(known map[string]string, again bool) map[string]string {
	out := map[string]string{}
	for _, m := range s.Anthropic {
		out[m] = routeMessages
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	slots := make(chan struct{}, probeConcurrency)
	var unknown []string
	for _, m := range s.OpenAI {
		r, ok := known[m]
		if ok && r != routeMessages {
			out[m] = r
		}
		if again || !ok || r == routeMessages {
			unknown = append(unknown, m)
		}
	}
	// Probes start only once out has every known route: a write to it
	// beside a running probe goroutine would race.
	for _, m := range unknown {
		wg.Add(1)
		go func(m string) {
			defer wg.Done()
			slots <- struct{}{}
			r, err := s.Probe(m)
			<-slots
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				if out[m] != "" {
					return // the route it had
				}
				fmt.Fprintf(s.Warn, "prism: left out %s: couldn't ask the gateway which API serves it: %v\n", m, err)
				return
			}
			out[m] = r
		}(m)
	}
	wg.Wait()
	return out
}

// probeConcurrency caps the route probes in flight. A fresh setup probes
// every OpenAI model the cluster lists, and all at once the gateway
// rate-limits most of them — each such model is then left out until a
// later run.
const probeConcurrency = 2

// probeRateLimitWait is how long a rate-limited probe waits before its one
// retry when the reply carries no usable Retry-After, and the most it
// waits when one does.
var probeRateLimitWait = 2 * time.Second

// byRoute groups placed models per route, sorted.
func byRoute(placed map[string]string) map[string][]string {
	out := map[string][]string{}
	for m, r := range placed {
		out[r] = append(out[r], m)
	}
	for _, ms := range out {
		sort.Strings(ms)
	}
	return out
}

// probeOpenAIRoute asks the gateway, through the router, whether model is
// served on /v1/responses. The gateway's refusal names the other route;
// success, or a 400 with some other complaint, means Responses. Any other
// status is no answer about the route, so it is an error: a rate limit, a
// 404 (the cluster can list a model before the provider serves it), a
// server error, or a 403, which is how prism itself refuses a request
// while the circuit breaker is open or the login has lapsed. The model is
// left out and probed again next time. A rate limit is first retried once,
// after a short wait.
// It is one tiny real request per model, made only for a model the
// tool's config doesn't have yet, or with --overwrite.
func probeOpenAIRoute(port int, model string) (string, error) {
	route, retryAfter, err := probeOpenAIRouteOnce(port, model)
	if retryAfter > 0 {
		time.Sleep(retryAfter)
		route, _, err = probeOpenAIRouteOnce(port, model)
	}
	return route, err
}

// probeOpenAIRouteOnce is one probe. A 429 also returns how long to wait
// before trying again.
func probeOpenAIRouteOnce(port int, model string) (string, time.Duration, error) {
	body, _ := json.Marshal(map[string]any{
		"model":             model,
		"input":             "Reply with OK.",
		"max_output_tokens": 16,
	})
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		fmt.Sprintf("http://127.0.0.1:%d/v1/responses", port), bytes.NewReader(body))
	if err != nil {
		return "", 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	setProbeHeaders(req, "route-probe")
	// Setup's own traffic, not the agent's: keep it out of a beam's
	// recorded session.
	req.Header.Set(egress.InternalHeader, "1")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", 0, err
	}
	defer resp.Body.Close()
	reply, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusBadRequest {
		err := fmt.Errorf("the router answered %d: %s", resp.StatusCode, bytes.TrimSpace(reply))
		if resp.StatusCode == http.StatusTooManyRequests {
			return "", retryWait(resp.Header.Get("Retry-After")), err
		}
		return "", 0, err
	}
	if chatcompat.RefusesResponses(resp.StatusCode, reply) {
		return routeChat, 0, nil
	}
	return routeResponses, 0, nil
}

// retryWait reads a Retry-After in seconds, capped at probeRateLimitWait,
// which is also the default.
func retryWait(h string) time.Duration {
	if n, err := strconv.Atoi(strings.TrimSpace(h)); err == nil && n >= 0 {
		if d := time.Duration(n) * time.Second; d < probeRateLimitWait {
			return max(d, time.Millisecond)
		}
	}
	return probeRateLimitWait
}

// piThinkingLevels are Pi's thinking levels above off, in Pi's order.
var piThinkingLevels = []string{"minimal", "low", "medium", "high", "xhigh", "max"}

// thinkingProbePrompt takes a little working out, so a model thinks
// about it at a level where it thinks at all.
const thinkingProbePrompt = "A shop sells pens at 3 for $2. How much do 18 pens cost? Reply with just the amount."

// probeChatThinking asks the gateway, through the router, which
// reasoning_effort values make a chat/completions-only model think: one
// short request per level in piThinkingLevels. A level counts when a
// readable 200 reply carries reasoning; a 400 (the gateway refusing the
// level) or a readable 200 without reasoning doesn't. Kimi K2.5 and GLM-5
// think only at "high" (2026-11-29): "minimal", "xhigh" and "max" are
// refused, "low" and "medium" accepted and ignored. Anything else (a
// rate limit, a 404, a 5xx, another status, an unreadable reply) is no
// answer, so it is an error and the model is asked again next time, as
// with probeOpenAIRoute. It runs when a model is first added (an entry's
// levels survive --overwrite); a 64-token reply limit still shows the
// reasoning.
func probeChatThinking(port int, model string) (map[string]bool, error) {
	out := map[string]bool{}
	for _, level := range piThinkingLevels {
		body, _ := json.Marshal(map[string]any{
			"model":            model,
			"messages":         []map[string]string{{"role": "user", "content": thinkingProbePrompt}},
			"max_tokens":       64,
			"reasoning_effort": level,
		})
		thinks, err := chatThinksAt(port, body)
		if err != nil {
			return nil, fmt.Errorf("reasoning_effort %s: %w", level, err)
		}
		if thinks {
			out[level] = true
		}
	}
	return out, nil
}

func chatThinksAt(port int, body []byte) (bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		fmt.Sprintf("http://127.0.0.1:%d/v1/chat/completions", port), bytes.NewReader(body))
	if err != nil {
		return false, err
	}
	req.Header.Set("Content-Type", "application/json")
	setProbeHeaders(req, "thinking-probe")
	// Off the beam, as the route probe is.
	req.Header.Set(egress.InternalHeader, "1")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	reply, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode == http.StatusBadRequest {
		return false, nil
	}
	if resp.StatusCode != http.StatusOK {
		return false, fmt.Errorf("the router answered %d: %s", resp.StatusCode, bytes.TrimSpace(reply))
	}
	var parsed struct {
		Choices []struct {
			Message struct {
				Reasoning        string `json:"reasoning"`
				ReasoningContent string `json:"reasoning_content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(reply, &parsed); err != nil || len(parsed.Choices) == 0 {
		return false, fmt.Errorf("unreadable reply: %.200s", bytes.TrimSpace(reply))
	}
	m := parsed.Choices[0].Message
	return m.Reasoning != "" || m.ReasoningContent != "", nil
}

// configModelApps is the model list for an explicit config command: a
// live look, as `prism models` takes (and, like it, refreshing the
// daemon's copy), falling back to that copy when the cluster can't be
// asked, unless model_discovery is off.
func configModelApps(cfg *config.Config) ([]tshwrap.App, error) {
	apps, listedAs, err := clusterAppsFrom(cfg)
	if err == nil {
		if cfg.ModelDiscoveryEnabled() {
			if err := saveModelsCache(apps, listedAs, time.Now()); err != nil {
				fmt.Fprintf(os.Stderr, "prism: could not update the cached model list: %v\n", err)
			}
		}
		return apps, nil
	}
	c, cerr := loadModelsCache()
	if cerr != nil || !cfg.ModelDiscoveryEnabled() {
		return nil, fmt.Errorf("can't read the cluster's model list: %w", err)
	}
	fmt.Fprintf(os.Stderr, "prism: couldn't ask the cluster (%v); using the list cached %s ago\n",
		err, time.Since(c.FetchedAt).Round(time.Minute))
	return c.Apps, nil
}

// launchModelApps is the model list for a launch, which never asks the
// cluster: the daemon's cached copy, or nothing (with one line saying
// why) so the tool starts anyway with whatever its config already has.
func launchModelApps(cfg *config.Config, tool string) []tshwrap.App {
	if !cfg.ModelDiscoveryEnabled() {
		return nil
	}
	apps, err := cachedApps(cfg)
	if err != nil {
		if !quiet() {
			fmt.Fprintf(os.Stderr, "prism: not refreshing %s's \"via prism\" models: %v\n", tool, err)
		}
		return nil
	}
	return apps
}

// localPort is the router port from the state file, or the default.
func localPort() int {
	s, _ := state.Load()
	if s != nil && s.LocalPort != 0 {
		return s.LocalPort
	}
	return defaultLocalPort
}

var errNoViaPrismModels = errors.New("the cluster's model list is empty")
