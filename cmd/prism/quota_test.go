package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/webvictim/prism/internal/config"
	"github.com/webvictim/prism/internal/quota"
	"github.com/webvictim/prism/internal/tshwrap"
	usagepkg "github.com/webvictim/prism/internal/usage"
)

const quotaFixture = `[{"kind":"llm_endpoint_quota","metadata":{"name":"anthropic"},
  "status":{"active_windows":[{"interval_name":"daily","starts_at":"2026-11-22T00:00:00Z",
  "ends_at":"2026-11-23T00:00:00Z","input_tokens":"6752","output_tokens":"56067"}]}}]`

// fakeQuotaDeps records whether tctl ran, and against which cluster.
type fakeQuotaDeps struct {
	st       *tshwrap.Status
	stErr    error
	out      string
	tctlErr  error
	tctlRan  bool
	gotProxy string
	gotArgs  []string
	apps     []tshwrap.App
	appsErr  error
}

func (f *fakeQuotaDeps) deps() quotaDeps {
	return quotaDeps{
		apps:   func(*config.Config) ([]tshwrap.App, error) { return f.apps, f.appsErr },
		status: func() (*tshwrap.Status, error) { return f.st, f.stErr },
		tctl: func(_ context.Context, proxy string, args ...string) ([]byte, error) {
			f.tctlRan, f.gotProxy, f.gotArgs = true, proxy, args
			return []byte(f.out), f.tctlErr
		},
	}
}

func liveLogin() *tshwrap.Status {
	return &tshwrap.Status{Cluster: "fresh-beans.beams.sh", ValidUntil: time.Now().Add(time.Hour)}
}

func TestReadQuotaNeverRunsTctlWithoutALogin(t *testing.T) {
	cfg := &config.Config{Proxy: "fresh-beans.beams.sh:443"}
	for name, st := range map[string]*tshwrap.Status{
		"never logged in": {},
		"expired":         {Cluster: "fresh-beans.beams.sh", ValidUntil: time.Now().Add(-time.Minute)},
	} {
		f := &fakeQuotaDeps{st: st}
		r, err := readQuota(context.Background(), cfg, f.deps())
		if err != nil || r.Endpoints != nil || r.Problem == "" {
			t.Errorf("%s: got %+v %v", name, r, err)
		}
		if f.tctlRan {
			// Without a live login tctl could start an SSO login.
			t.Errorf("%s: tctl ran", name)
		}
	}
}

func TestReadQuotaNeedsAConfiguredProxy(t *testing.T) {
	f := &fakeQuotaDeps{st: liveLogin(), out: quotaFixture}
	t.Setenv("BEAM_ID", "")
	r, err := readQuota(context.Background(), &config.Config{}, f.deps())
	if err != nil || r.Problem != quotaNoProxy || f.tctlRan {
		t.Errorf("got %q %v, tctl ran: %v", r.Problem, err, f.tctlRan)
	}
}

func TestReadQuotaNamesTheConfiguredCluster(t *testing.T) {
	cfg := &config.Config{Proxy: "fresh-beans.beams.sh:443"}
	f := &fakeQuotaDeps{st: liveLogin(), out: quotaFixture}
	r, err := readQuota(context.Background(), cfg, f.deps())
	if err != nil || r.Problem != "" || len(r.Endpoints) != 1 || r.Endpoints[0].Windows[0].OutputTokens != 56067 {
		t.Fatalf("got %+v %v", r, err)
	}
	if f.gotProxy != cfg.Proxy {
		t.Errorf("tctl aimed at %q, want the configured proxy", f.gotProxy)
	}
	if got, err := tctlArgs(f.gotProxy, f.gotArgs...); err != nil || got[0] != "--auth-server=fresh-beans.beams.sh:443" {
		t.Errorf("tctl args %v, %v", got, err)
	}
}

func TestReadQuotaExpectedRefusals(t *testing.T) {
	cfg := &config.Config{Proxy: "fresh-beans.beams.sh:443"}
	for name, tc := range map[string]struct {
		err     error
		problem string
		isErr   bool
	}{
		"tbot-like denial": {errors.New(`ERROR: getting resource "" of type "llm_endpoint_quota"` + "\n\taccess denied to perform action \"create\" on \"app_server\""), quotaNotAllowed, false},
		"no tctl":          {errNoTctl, quotaNoTctl, false},
		"other failure":    {errors.New("connection refused"), "", true},
	} {
		f := &fakeQuotaDeps{st: liveLogin(), tctlErr: tc.err}
		r, err := readQuota(context.Background(), cfg, f.deps())
		if r.Problem != tc.problem || (err != nil) != tc.isErr {
			t.Errorf("%s: got %q %v", name, r.Problem, err)
		}
	}
}

func TestCaptureTctlQuietRefusesWithoutAProxy(t *testing.T) {
	if _, err := captureTctlQuiet(context.Background(), "", "get", "llm_endpoint_quota"); err == nil {
		t.Fatal("ran tctl without naming a cluster")
	}
}

func TestQuotaRefresherSchedule(t *testing.T) {
	t0 := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	r := newQuotaRefresher(t0)
	if r.due(t0.Add(10*time.Second), false) {
		t.Fatal("due before the first try")
	}
	now := t0.Add(quotaFirstTry)
	if !r.due(now, false) {
		t.Fatal("first try not due")
	}
	r.done(now, nil)

	// Every quotaEvery whether or not this machine sent anything: not on
	// the next tick, due on the one after.
	tick := func(d time.Duration, nudged bool) bool {
		now = now.Add(d)
		return r.due(now, nudged)
	}
	if tick(time.Minute, false) {
		t.Fatal("refresh after 1 minute")
	}
	if !tick(time.Minute, false) {
		t.Fatal("refresh not due after 2 minutes")
	}
	r.done(now, nil)

	// A nudge right away is ignored, a few seconds later honoured.
	if tick(time.Second, true) {
		t.Fatal("nudge inside the gap honoured")
	}
	if !tick(quotaNudgeGap, true) {
		t.Fatal("nudge ignored")
	}
	r.done(now, nil)

	// A night's sleep: the first tick after waking waits out the grace.
	if tick(8*time.Hour, false) {
		t.Fatal("due straight after a wake")
	}
	if !tick(quotaWakeGrace, false) {
		t.Fatal("not due after the wake grace")
	}

	// Failures back off.
	if w := r.done(now, errors.New("boom")); w != quotaRetryMin {
		t.Fatalf("first retry in %s", w)
	}
	if w := r.done(now, errors.New("boom")); w != 2*quotaRetryMin {
		t.Fatalf("second retry in %s", w)
	}
	for range 10 {
		r.done(now, errors.New("boom"))
	}
	if w := r.done(now, errors.New("boom")); w != quotaRetryMax {
		t.Fatalf("retry capped at %s", w)
	}
}

// The daemon's own loop: a tick a minute, delivered a little late as
// tickers are, and done() once the read is over. Reads land every
// quotaEvery rather than slipping to the tick after, which is what they
// did when done() scheduled the next read a full quotaEvery out.
func TestQuotaRefresherKeepsItsCadence(t *testing.T) {
	t0 := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	r := newQuotaRefresher(t0)
	var reads []time.Time
	tick := func(now time.Time) {
		if r.due(now, false) {
			reads = append(reads, now)
			r.done(now.Add(800*time.Millisecond), nil)
		}
	}
	tick(t0.Add(quotaFirstTry))
	for k := 1; k <= 30; k++ {
		tick(t0.Add(time.Duration(k)*time.Minute + 3*time.Millisecond))
	}
	// The first read is the 20s one; from the second on, the ticks decide.
	for i := 2; i < len(reads); i++ {
		if gap := reads[i].Sub(reads[i-1]).Round(time.Second); gap != quotaEvery {
			t.Fatalf("read %d came %s after the one before, want %s", i, gap, quotaEvery)
		}
	}
	if len(reads) != 16 {
		t.Fatalf("%d reads in 30 minutes, want 16", len(reads))
	}
}

func writeUsageRecords(t *testing.T, recs ...usagepkg.Record) {
	t.Helper()
	dir, err := usagepkg.Dir()
	if err != nil {
		t.Fatal(err)
	}
	w, err := usagepkg.NewWriter(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range recs {
		w.Write(r)
	}
	_ = w.Close()
}

func TestEstimatedRows(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	const proxy = "fresh-beans.beams.sh:443"
	now := time.Now().UTC()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	writeUsageRecords(t,
		usagepkg.Record{Timestamp: now.Add(-time.Minute), Backend: "anthropic", Proxy: proxy, InputTokens: 10, OutputTokens: 1000},
		usagepkg.Record{Timestamp: now.Add(-2 * time.Minute), Backend: "anthropic", Proxy: proxy, InputTokens: 5, OutputTokens: 500},
		// Another cluster's, and yesterday's, don't count.
		usagepkg.Record{Timestamp: now.Add(-time.Minute), Backend: "anthropic", Proxy: "odd-firefly.beams.sh:443", OutputTokens: 1e6},
		usagepkg.Record{Timestamp: today.Add(-time.Hour), Backend: "anthropic", Proxy: proxy, OutputTokens: 1e6},
	)
	cfg := &config.Config{Proxy: proxy}
	// The last good reading was yesterday's daily window; the login has
	// since lapsed.
	ys, ye := today.Add(-24*time.Hour), today
	c := &quota.Cache{Proxy: proxy, FetchedAt: ys.Add(time.Hour), Problem: "no live tsh login",
		Endpoints: []quota.Endpoint{{Name: "anthropic", Windows: []quota.Window{{Interval: "daily", StartsAt: &ys, EndsAt: &ye, OutputTokens: 77}}}}}

	rows := quotaRows(cfg, c, now)
	if len(rows) != 1 || !rows[0].Estimated || rows[0].App != "anthropic" {
		t.Fatalf("rows: %+v", rows)
	}
	r := rows[0]
	if r.Window.OutputTokens != 1500 || r.Window.InputTokens != 15 || !r.Window.StartsAt.Equal(today) {
		t.Errorf("counted %+v", r.Window)
	}
	if !r.HasPct || r.Pct != 0.03 {
		t.Errorf("pct %v against %+v", r.Pct, r.Limit)
	}
	// openai has no records in the window: no row, rather than a 0%.
	for _, row := range rows {
		if row.App == "openai" {
			t.Error("estimated an app this machine didn't use")
		}
	}

	// A read that worked and found no quota means there is none.
	none := &quota.Cache{Proxy: proxy, FetchedAt: now}
	if rows := quotaRows(cfg, none, now); len(rows) != 0 {
		t.Errorf("estimated for a cluster without quotas: %+v", rows)
	}
	// No evidence at all: nothing...
	if rows := quotaRows(cfg, &quota.Cache{Proxy: proxy, Problem: "no live tsh login"}, now); len(rows) != 0 {
		t.Errorf("estimated without evidence: %+v", rows)
	}
	// ...unless quota_limits says there is a quota.
	cfg.QuotaLimits = "anthropic=5M"
	if rows := quotaRows(cfg, nil, now); len(rows) != 1 || rows[0].Limit.Source != quota.SourceConfig {
		t.Errorf("with quota_limits: %+v", rows)
	}
}

func TestEstimateIsMarkedEverywhere(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	const proxy = "fresh-beans.beams.sh:443"
	now := time.Now()
	writeUsageRecords(t, usagepkg.Record{Timestamp: now.Add(-time.Minute), Backend: "anthropic", Proxy: proxy, OutputTokens: 250_000})
	cfg := &config.Config{Proxy: proxy, QuotaLimits: "anthropic=5M"}

	var buf bytes.Buffer
	printQuotaSection(&buf, cfg, now)
	if out := buf.String(); !strings.Contains(out, "≈250.0k") || !strings.Contains(out, "≈5.0%") || !strings.Contains(out, "usually higher") {
		t.Errorf("prism usage:\n%s", out)
	}
	if line := quotaStatusLine(cfg, now); !strings.Contains(line, "≈5.0%") || !strings.Contains(line, "estimated") {
		t.Errorf("status line: %q", line)
	}
	q := buildQuotaJSON(cfg, now)
	if q == nil || q.FetchedAt != nil || len(q.Apps) != 1 || !q.Apps[0].Approximate {
		t.Errorf("json: %+v", q)
	}
}

// status --json prints every key: a window with no known limit gives
// null for its limit and where it came from, not a missing key.
func TestQuotaJSONUnknownLimitIsNull(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	const proxy = "fresh-beans.beams.sh:443"
	now := time.Now().UTC()
	start, end := now.Add(-time.Hour), now.Add(time.Hour)
	dir, _ := config.Dir()
	if err := quota.Save(dir, &quota.Cache{Proxy: proxy, FetchedAt: now,
		Endpoints: []quota.Endpoint{{Name: "anthropic", Windows: []quota.Window{{Interval: "weekly", StartsAt: &start, EndsAt: &end, OutputTokens: 5}}}}}); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(buildQuotaJSON(&config.Config{Proxy: proxy}, now))
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{`"output_limit":null`, `"limit_source":null`, `"used_percent":null`} {
		if !strings.Contains(string(b), key) {
			t.Errorf("want %s in %s", key, b)
		}
	}
}

// A shell left exporting another cluster's TELEPORT_PROXY must not label
// the daemon's records: the configured proxy is where tsh actually goes.
func TestDaemonProxyPrefersTheConfiguredOne(t *testing.T) {
	defer tshwrap.SetProxy(tshwrap.Proxy())
	t.Setenv("TELEPORT_PROXY", "odd-firefly.beams.sh:443")
	tshwrap.SetProxy("fresh-beans.beams.sh:443")
	if got := daemonProxy(); got != "fresh-beans.beams.sh:443" {
		t.Errorf("got %q", got)
	}
	tshwrap.SetProxy("")
	if got := daemonProxy(); got != "odd-firefly.beams.sh:443" {
		t.Errorf("with nothing configured, the environment counts: %q", got)
	}
}

func TestStatuslineRequestReadIsBounded(t *testing.T) {
	r, w := io.Pipe() // held open, never written: a stalled caller
	defer w.Close()
	start := time.Now()
	b, err := readStatuslineRequest(r, 50*time.Millisecond)
	if err != nil || string(b) != statuslineEmptyRequest || time.Since(start) > time.Second {
		t.Fatalf("stalled stdin: %q %v after %v", b, err, time.Since(start))
	}
	b, err = readStatuslineRequest(strings.NewReader(`{"version":1,"key":"k"}`), time.Second)
	if err != nil || string(b) != `{"version":1,"key":"k"}` {
		t.Fatalf("normal request: %q %v", b, err)
	}
	if b, _ := readStatuslineRequest(strings.NewReader(""), time.Second); string(b) != statuslineEmptyRequest {
		t.Fatalf("empty stdin: %q", b)
	}
}

// A reading the daemon can no longer refresh (the login lapsed) is shown
// as an estimate: the tenant's count then, plus this machine's since.
func TestStaleReadingIsToppedUp(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	const proxy = "fresh-beans.beams.sh:443"
	now := time.Now().UTC()
	start := now.Add(-6 * time.Hour)
	end := start.Add(24 * time.Hour)
	readAt := now.Add(-4 * time.Hour)
	writeUsageRecords(t,
		usagepkg.Record{Timestamp: readAt.Add(-time.Minute), Backend: "anthropic", Proxy: proxy, OutputTokens: 9e6}, // already in the reading
		usagepkg.Record{Timestamp: now.Add(-time.Hour), Backend: "anthropic", Proxy: proxy, InputTokens: 7, OutputTokens: 250_000},
	)
	cfg := &config.Config{Proxy: proxy}
	c := &quota.Cache{Proxy: proxy, FetchedAt: readAt, Problem: fmt.Sprintf(quotaNoLogin, proxy),
		Endpoints: []quota.Endpoint{
			{Name: "anthropic", Windows: []quota.Window{{Interval: "daily", StartsAt: &start, EndsAt: &end, InputTokens: 100, OutputTokens: 750_000}}},
			{Name: "openai", Windows: []quota.Window{{Interval: "daily", StartsAt: &start, EndsAt: &end, OutputTokens: 5}}},
		}}

	rows := quotaRows(cfg, c, now)
	if len(rows) != 2 || !rowsEstimated(rows) || !rowsReadAt(rows).Equal(readAt) {
		t.Fatalf("rows: %+v", rows)
	}
	if w := rows[0].Window; w.OutputTokens != 1_000_000 || w.InputTokens != 107 || rows[0].Pct != 20 {
		t.Errorf("anthropic: %+v %v", w, rows[0].Pct)
	}
	// No traffic since: still the reading, still marked.
	if w := rows[1].Window; w.OutputTokens != 5 || !rows[1].Estimated {
		t.Errorf("openai: %+v", rows[1])
	}
	if got := statuslineLoginNote(c); got != "prism login expired" {
		t.Errorf("note %q", got)
	}
	// A recent reading stands as it is.
	c.FetchedAt = now.Add(-10 * time.Minute)
	if rows := quotaRows(cfg, c, now); rowsEstimated(rows) || rows[0].Window.OutputTokens != 750_000 {
		t.Errorf("fresh reading: %+v", rows)
	}
	for problem, want := range map[string]string{"": "", quotaNotAllowed: "", fmt.Sprintf(quotaNoLogin, proxy): "prism login expired"} {
		if got := statuslineLoginNote(&quota.Cache{FetchedAt: now, Problem: problem}); got != want {
			t.Errorf("%q: note %q", problem, got)
		}
	}
	if got := statuslineLoginNote(&quota.Cache{Problem: fmt.Sprintf(quotaNoLogin, proxy)}); got != "no prism login" {
		t.Errorf("never read: %q", got)
	}
}

// Teleport opens a new window only when usage is reported, so an app idle
// since the reset still reports yesterday's window, seen on fresh-beans
// 2026-11-26: openai's daily window ended 11-25 while anthropic's was
// today's. That app's quota is shown as today's window, from zero, not
// dropped.
func TestIdleAppsEndedWindowIsShownAsTheNextOne(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	const proxy = "fresh-beans.beams.sh:443"
	now := time.Date(2026, 11, 26, 16, 0, 0, 0, time.UTC)
	today := time.Date(2026, 11, 26, 0, 0, 0, 0, time.UTC)
	tomorrow := today.Add(24 * time.Hour)
	before, after := today.Add(-48*time.Hour), today.Add(-24*time.Hour)
	writeUsageRecords(t,
		// In the old window, so counted there and never in today's.
		usagepkg.Record{Timestamp: after.Add(-time.Hour), Backend: "openai", Proxy: proxy, OutputTokens: 63},
	)
	cfg := &config.Config{Proxy: proxy}
	c := &quota.Cache{Proxy: proxy, FetchedAt: now.Add(-5 * time.Minute),
		Endpoints: []quota.Endpoint{
			{Name: "anthropic", Windows: []quota.Window{{Interval: "daily", StartsAt: &today, EndsAt: &tomorrow, OutputTokens: 426_532}}},
			{Name: "openai", Windows: []quota.Window{{Interval: "daily", StartsAt: &before, EndsAt: &after, InputTokens: 22, OutputTokens: 63}}},
		}}

	rows := quotaRows(cfg, c, now)
	if len(rows) != 2 || rowsEstimated(rows) {
		t.Fatalf("rows: %+v", rows)
	}
	w := rows[1].Window
	if rows[1].App != "openai" || !w.StartsAt.Equal(today) || !w.EndsAt.Equal(tomorrow) ||
		w.InputTokens != 0 || w.OutputTokens != 0 || !rows[1].HasPct || rows[1].Pct != 0 {
		t.Errorf("openai: %+v", rows[1])
	}

	// A stale reading is topped up from the new window's start, not from
	// the reading, which came before the reset.
	c.FetchedAt = today.Add(-2 * time.Hour)
	writeUsageRecords(t,
		usagepkg.Record{Timestamp: today.Add(-time.Hour), Backend: "openai", Proxy: proxy, OutputTokens: 1000},
		usagepkg.Record{Timestamp: now.Add(-time.Hour), Backend: "openai", Proxy: proxy, OutputTokens: 6},
	)
	rows = quotaRows(cfg, c, now)
	if len(rows) != 2 || rows[1].Window.OutputTokens != 6 {
		t.Errorf("stale: %+v", rows)
	}

	// An interval that can't be moved forward is still left out.
	start, end := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	c.FetchedAt = now.Add(-5 * time.Minute)
	c.Endpoints[1].Windows = []quota.Window{{Interval: "monthly", StartsAt: &start, EndsAt: &end}}
	if rows := quotaRows(cfg, c, now); len(rows) != 1 {
		t.Errorf("monthly: %+v", rows)
	}
}

// appsListing is `tsh apps ls --format=json` from a v19 tsh, as a beam's
// tsh printed it on fresh-beans, trimmed to the inference block.
const appsListing = `[
 {"metadata":{"name":"anthropic"},"spec":{"inference":{"format":"anthropic","provider":"bedrock",
   "models":[{"name":"claude-opus-5-5"}],
   "quota":{"requests":{},"intervals":[{"interval":"daily","input_tokens":35000000,"output_tokens":5000000,"reset_options":{}}]}}}},
 {"metadata":{"name":"openai"},"spec":{"inference":{"format":"openai","provider":"bedrock",
   "quota":{"intervals":[{"interval":"lifetime","input_tokens":"90000000","output_tokens":"30000000"}]}}}},
 {"metadata":{"name":"grafana"},"spec":{}}
]`

func TestAppLimitsFromAV19Listing(t *testing.T) {
	var apps []tshwrap.App
	if err := json.Unmarshal([]byte(appsListing), &apps); err != nil {
		t.Fatal(err)
	}
	got := appLimits(apps)
	if len(got) != 2 {
		t.Fatalf("got %+v", got)
	}
	a, o := got[0].Intervals[0], got[1].Intervals[0]
	if got[0].App != "anthropic" || a.Interval != "daily" || a.OutputTokens != 5e6 || a.InputTokens != 35e6 {
		t.Errorf("anthropic: %+v", got[0])
	}
	// protojson's string-encoded integers must parse too.
	if got[1].App != "openai" || o.Interval != "lifetime" || o.OutputTokens != 30e6 || o.InputTokens != 90e6 {
		t.Errorf("openai: %+v", got[1])
	}
	if len(apps[0].Spec.Inference.Models) != 1 {
		t.Error("the model list was lost")
	}
}

func TestAppLimitsFromAnOlderTsh(t *testing.T) {
	var apps []tshwrap.App
	_ = json.Unmarshal([]byte(`[{"metadata":{"name":"anthropic"},"spec":{"inference":{"format":"anthropic"}}}]`), &apps)
	if got := appLimits(apps); got != nil {
		t.Errorf("no quota field must mean no limits: %+v", got)
	}
}

// The beam-user case: the limits are readable, the usage refused.
func TestReadQuotaKeepsTheLimitsWhenUsageIsRefused(t *testing.T) {
	var apps []tshwrap.App
	_ = json.Unmarshal([]byte(appsListing), &apps)
	cfg := &config.Config{Proxy: "fresh-beans.beams.sh:443"}
	f := &fakeQuotaDeps{st: liveLogin(), apps: apps,
		tctlErr: errors.New("access denied to perform action \"create\" on \"app_server\"")}
	r, err := readQuota(context.Background(), cfg, f.deps())
	if err != nil || r.Problem != quotaNotAllowed || r.Endpoints != nil || len(r.Limits) != 2 {
		t.Fatalf("got %+v %v", r, err)
	}
	// And with no login at all: limits still, and tctl never runs.
	f = &fakeQuotaDeps{st: &tshwrap.Status{}, apps: apps}
	r, _ = readQuota(context.Background(), cfg, f.deps())
	if len(r.Limits) != 2 || f.tctlRan {
		t.Errorf("no login: %+v, tctl ran %v", r, f.tctlRan)
	}
	// A failed listing costs only the limits.
	f = &fakeQuotaDeps{st: liveLogin(), appsErr: errors.New("tsh too slow"), out: quotaFixture}
	r, err = readQuota(context.Background(), cfg, f.deps())
	if err != nil || r.Limits != nil || len(r.Endpoints) != 1 {
		t.Errorf("failed listing: %+v %v", r, err)
	}
}

func TestQuotaProxyInsideABeam(t *testing.T) {
	t.Setenv("TELEPORT_PROXY", "fresh-beans.beams.sh:443")
	t.Setenv("BEAM_ID", "")
	if got := quotaProxy(&config.Config{}); got != "" {
		t.Errorf("outside a beam, TELEPORT_PROXY must not count: %q", got)
	}
	t.Setenv("BEAM_ID", "157b24b2-a00f-4923-a93a-d1a9adf5673d")
	if got := quotaProxy(&config.Config{}); got != "fresh-beans.beams.sh:443" {
		t.Errorf("in a beam: %q", got)
	}
	if got := quotaProxy(&config.Config{Proxy: "odd-firefly.beams.sh:443"}); got != "odd-firefly.beams.sh:443" {
		t.Errorf("the configured proxy always wins: %q", got)
	}
}

func TestStatuslineAccountLabel(t *testing.T) {
	const proxy = "fresh-beans.beams.sh:443"
	const expired = "prism login expired"
	for _, c := range []struct {
		mode, beam, note, want string
	}{
		{config.StatuslineBeamOn, "beam: quiet-otter", "", "beam: quiet-otter"},
		{config.StatuslineBeamOn, "beam: quiet-otter", expired, "beam: quiet-otter • prism login expired"},
		// A daemon that can't say which beam: the tenant.
		{config.StatuslineBeamOn, "", "", "fresh-beans"},
		{config.StatuslineBeamCluster, "", expired, "fresh-beans • prism login expired"},
		{config.StatuslineBeamOn, "unrecorded", expired, "unrecorded • prism login expired"},
		// Display off: nothing, until the login lapses.
		{config.StatuslineBeamOff, "", "", ""},
		{config.StatuslineBeamOff, "", expired, expired},
	} {
		if got := statuslineAccountLabel(c.mode, c.beam, proxy, c.note); got != c.want {
			t.Errorf("%+v: got %q", c, got)
		}
	}
}

// Usage files that can't be read print no "this machine" line: a 0
// there would read as a real count.
func TestThisMachineLineSkipsUnreadableUsage(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a file whatever its mode")
	}
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	const proxy = "fresh-beans.beams.sh:443"
	now := time.Now().UTC()
	start, end := now.Add(-time.Hour), now.Add(time.Hour)
	dir, _ := config.Dir()
	if err := quota.Save(dir, &quota.Cache{Proxy: proxy, FetchedAt: now,
		Endpoints: []quota.Endpoint{{Name: "anthropic", Windows: []quota.Window{{Interval: "daily", StartsAt: &start, EndsAt: &end, OutputTokens: 5}}}}}); err != nil {
		t.Fatal(err)
	}
	writeUsageRecords(t, usagepkg.Record{Timestamp: now.Add(-time.Minute), Backend: "anthropic", Proxy: proxy, OutputTokens: 7})
	cfg := &config.Config{Proxy: proxy}

	var buf bytes.Buffer
	printQuotaSection(&buf, cfg, now)
	if !strings.Contains(buf.String(), "this machine, same windows: anthropic 7") {
		t.Fatalf("readable usage:\n%s", buf.String())
	}

	usageDir, _ := usagepkg.Dir()
	files, _ := filepath.Glob(filepath.Join(usageDir, "*"))
	for _, f := range files {
		if err := os.Chmod(f, 0); err != nil {
			t.Fatal(err)
		}
		defer os.Chmod(f, 0o600)
	}
	buf.Reset()
	printQuotaSection(&buf, cfg, now)
	if strings.Contains(buf.String(), "this machine") {
		t.Errorf("unreadable usage still printed a count:\n%s", buf.String())
	}
}

// quota_limits sets the output limit only, so the input limit shown
// beside it is still the assumed one and carries the mark.
func TestConfiguredLimitMarksTheAssumedInputLimit(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	const proxy = "fresh-beans.beams.sh:443"
	now := time.Now().UTC()
	start, end := now.Add(-time.Hour), now.Add(time.Hour)
	dir, _ := config.Dir()
	if err := quota.Save(dir, &quota.Cache{Proxy: proxy, FetchedAt: now,
		Endpoints: []quota.Endpoint{{Name: "openai", Windows: []quota.Window{{Interval: "daily", StartsAt: &start, EndsAt: &end, InputTokens: 14_000_000, OutputTokens: 500_000}}}}}); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	printQuotaSection(&buf, &config.Config{Proxy: proxy, QuotaLimits: "openai=5M"}, now)
	if out := buf.String(); !strings.Contains(out, "/ 35.0M*)") || !strings.Contains(out, "* assumed") {
		t.Errorf("the assumed input limit isn't marked:\n%s", out)
	}
}

// model_discovery=false switches the apps listing off, and the daemon
// reads the quota every 2 minutes: the read must not list the cluster
// instead of the cache it may not use.
func TestQuotaAppsListsNothingWithDiscoveryOff(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses shell fixtures")
	}
	bin := t.TempDir()
	log := fakeTsh(t, bin, true, true)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	prev := tshwrap.Proxy()
	tshwrap.SetProxy("cluster.example.com:443")
	t.Cleanup(func() { tshwrap.SetProxy(prev) })
	off := false
	apps, err := quotaApps(&config.Config{ModelDiscovery: &off})
	calls, _ := os.ReadFile(log)
	if err != nil || len(apps) != 0 || len(calls) != 0 {
		t.Errorf("apps %v, err %v, tsh calls:\n%s", apps, err, calls)
	}
}
