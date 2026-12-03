package usage

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestWriterAndLoad(t *testing.T) {
	dir := t.TempDir()
	w, err := NewWriter(dir)
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	w.Write(Record{Timestamp: now, Model: "claude-opus-4-6", Backend: "anthropic", InputTokens: 100, OutputTokens: 20})
	w.Write(Record{Timestamp: now, Model: "gpt-4o", Backend: "openai", InputTokens: 50, OutputTokens: 5})
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	// The current month's file should exist.
	if _, err := os.Stat(filepath.Join(dir, monthFile(now))); err != nil {
		t.Fatalf("monthly file not written: %v", err)
	}

	records, err := Load(dir, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 2 {
		t.Fatalf("got %d records, want 2", len(records))
	}
	if records[0].Model != "claude-opus-4-6" || records[0].InputTokens != 100 {
		t.Errorf("first record = %+v", records[0])
	}
}

func TestWriterFillsTimestamp(t *testing.T) {
	dir := t.TempDir()
	w, err := NewWriter(dir)
	if err != nil {
		t.Fatal(err)
	}
	w.Write(Record{Model: "m", Backend: "anthropic", InputTokens: 1})
	w.Close()

	records, err := Load(dir, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 1 || records[0].Timestamp.IsZero() {
		t.Fatalf("timestamp not filled in: %+v", records)
	}
}

func TestLoadSinceFilter(t *testing.T) {
	dir := t.TempDir()
	w, err := NewWriter(dir)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	w.Write(Record{Timestamp: now.Add(-2 * time.Hour), Model: "old", Backend: "anthropic", InputTokens: 1})
	w.Write(Record{Timestamp: now, Model: "new", Backend: "anthropic", InputTokens: 2})
	w.Close()

	records, err := Load(dir, now.Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 1 || records[0].Model != "new" {
		t.Fatalf("since filter failed: %+v", records)
	}
}

// Files are named by UTC month, so a start time that is still November in
// UTC but already December in the caller's zone must still read November.
func TestLoadSinceInAZoneAheadOfUTC(t *testing.T) {
	dir := t.TempDir()
	w, err := NewWriter(dir)
	if err != nil {
		t.Fatal(err)
	}
	rec := time.Date(2026, 11, 30, 20, 0, 0, 0, time.UTC)
	w.Write(Record{Timestamp: rec, Backend: "anthropic", OutputTokens: 42})
	w.Close()
	since := time.Date(2026, 11, 30, 19, 0, 0, 0, time.UTC).In(time.FixedZone("AEST", 10*3600)) // Dec 1 05:00 there
	records, err := Load(dir, since)
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 1 {
		t.Fatalf("got %d records, want 1 (since %s, record %s)", len(records), since, rec)
	}
}

// Load skips a line older than its start by the timestamp the Writer puts
// first, without decoding the rest; a line in any other shape is decoded
// and filtered as before.
func TestLoadSkipsOldLinesByTheirTimestamp(t *testing.T) {
	dir := t.TempDir()
	w, err := NewWriter(dir)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC()
	w.Write(Record{Timestamp: at, Backend: "anthropic", OutputTokens: 1})
	w.Close()
	b, err := os.ReadFile(filepath.Join(dir, monthFile(at)))
	if err != nil {
		t.Fatal(err)
	}
	if !olderThan(b, at.Add(time.Nanosecond)) || olderThan(b, at) {
		t.Fatalf("the Writer's line isn't read by its prefix: %s", b)
	}

	// ts not first: decoded, and still filtered.
	old, cur := at.Add(-2*time.Hour).Format(time.RFC3339Nano), at.Format(time.RFC3339Nano)
	lines := `{"backend":"anthropic","ts":"` + old + `"}` + "\n" + `{"backend":"openai","ts":"` + cur + `"}` + "\n"
	if err := os.WriteFile(filepath.Join(dir, monthFile(at)), []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}
	records, err := Load(dir, at.Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 1 || records[0].Backend != "openai" {
		t.Fatalf("records = %+v, want only the newer openai one", records)
	}

	// Load goes by the prefix: a line that leads with an old ts is skipped
	// even when decoding it would give the later duplicate's newer one.
	lines = `{"ts":"` + old + `","backend":"anthropic","ts":"` + cur + `"}` + "\n"
	if err := os.WriteFile(filepath.Join(dir, monthFile(at)), []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}
	if records, err := Load(dir, at.Add(-time.Hour)); err != nil || len(records) != 0 {
		t.Fatalf("Load decoded a line its prefix dates before the start: %+v, %v", records, err)
	}
}

func TestFilesForRangeIncludesLegacyFile(t *testing.T) {
	parent := t.TempDir()
	dir := filepath.Join(parent, "usage")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	legacy := filepath.Join(parent, "usage.jsonl")
	if err := os.WriteFile(legacy, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	paths, err := FilesForRange(dir, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) != 1 || paths[0] != legacy {
		t.Fatalf("paths = %v, want just the legacy file", paths)
	}
}

func TestSummary(t *testing.T) {
	records := []Record{
		{Model: "a", Backend: "anthropic", InputTokens: 10, OutputTokens: 1, CacheRead: 5, CacheCreate: 2},
		{Model: "a", Backend: "anthropic", InputTokens: 20, OutputTokens: 2},
		{Model: "b", Backend: "openai", InputTokens: 1000, OutputTokens: 100},
	}
	sums := Summary(records)
	if len(sums) != 2 {
		t.Fatalf("got %d summaries, want 2", len(sums))
	}
	// Sorted by total tokens descending — "b" first.
	if sums[0].Model != "b" || sums[0].Requests != 1 {
		t.Errorf("first summary = %+v, want model b", sums[0])
	}
	a := sums[1]
	if a.Model != "a" || a.Requests != 2 || a.InputTokens != 30 || a.OutputTokens != 3 || a.CacheRead != 5 || a.CacheCreate != 2 {
		t.Errorf("summary for a = %+v", a)
	}
}

func TestSummaryByProxy(t *testing.T) {
	records := []Record{
		{Proxy: "p1", InputTokens: 10, OutputTokens: 1},
		{Proxy: "p1", InputTokens: 20, OutputTokens: 2},
		{Proxy: "", InputTokens: 5},
	}
	sums := SummaryByProxy(records)
	if len(sums) != 2 {
		t.Fatalf("got %d summaries, want 2", len(sums))
	}
	if sums[0].Proxy != "p1" || sums[0].Requests != 2 || sums[0].InputTokens != 30 {
		t.Errorf("first summary = %+v", sums[0])
	}
	if sums[1].Proxy != "(unknown)" {
		t.Errorf("empty proxy = %q, want (unknown)", sums[1].Proxy)
	}
}

func TestFormatTokens(t *testing.T) {
	tests := []struct {
		n    int64
		want string
	}{
		{890, "890"},
		{45_300, "45.3k"},
		{1_200_000, "1.2M"},
		{0, "0"},
	}
	for _, tt := range tests {
		if got := FormatTokens(tt.n); got != tt.want {
			t.Errorf("FormatTokens(%d) = %q, want %q", tt.n, got, tt.want)
		}
	}
}

func TestSubstitutions(t *testing.T) {
	records := []Record{
		{Model: "claude-sonnet-5", RequestedModel: "claude-opus-5-5", Backend: "anthropic"},
		{Model: "claude-sonnet-5", RequestedModel: "claude-opus-5-5", Backend: "anthropic"},
		{Model: "openai.gpt-5.6-luna", RequestedModel: "openai.gpt-6-astra", Backend: "openai"},
		// Honoured requests carry no requested model and must not appear.
		{Model: "claude-sonnet-5", Backend: "anthropic"},
		// Nor must a record that names the same model twice, in any case.
		{Model: "claude-sonnet-5", RequestedModel: "Claude-Sonnet-5", Backend: "anthropic"},
		// Nor one where the gateway only added its vendor prefix. Records
		// like this were written before SameModel knew about prefixes, so
		// reading must discount them, not just writing.
		{Model: "openai.gpt-6-luna", RequestedModel: "gpt-6-luna", Backend: "openai"},
	}

	got := Substitutions(records)
	if len(got) != 2 {
		t.Fatalf("Substitutions() returned %d entries (%+v), want 2", len(got), got)
	}
	// Commonest first.
	if got[0].Requested != "claude-opus-5-5" || got[0].Served != "claude-sonnet-5" || got[0].Requests != 2 {
		t.Errorf("first entry = %+v, want claude-opus-5-5 → claude-sonnet-5 ×2", got[0])
	}
	if got[1].Requested != "openai.gpt-6-astra" || got[1].Backend != "openai" || got[1].Requests != 1 {
		t.Errorf("second entry = %+v, want the openai pair ×1", got[1])
	}
}

func TestSubstitutionsEmpty(t *testing.T) {
	if got := Substitutions([]Record{{Model: "claude-sonnet-5"}}); len(got) != 0 {
		t.Errorf("Substitutions() = %+v, want none", got)
	}
}

// Only a real swap may count as one. The prefixed pairs are what the
// gateway answers bare names with, captured from a live tenant.
func TestSameModel(t *testing.T) {
	cases := []struct {
		requested, served string
		want              bool
	}{
		{"claude-sonnet-5", "claude-sonnet-5", true},
		{"Claude-Sonnet-5", "claude-sonnet-5", true},
		{"gpt-6-luna", "openai.gpt-6-luna", true},
		{"openai.gpt-6-luna", "gpt-6-luna", true},
		{"glm-5", "zai.glm-5", true},
		{"kimi-k2.5", "moonshotai.kimi-k2.5", true},
		{"gpt-6.1-sol", "openai.gpt-6.1-sol", true},
		{"GPT-6-Luna", "openai.gpt-6-luna", true},

		{"claude-opus-5-5", "claude-sonnet-5", false},
		{"openai.gpt-6-astra", "openai.gpt-5.6-luna", false},
		{"gpt-6-astra", "openai.gpt-6-luna", false},
		{"glm-5", "zai.glm-5.1", false},
		{"glm-5", ".glm-5", false},
		{"", "openai.", false},
	}
	for _, c := range cases {
		if got := SameModel(c.requested, c.served); got != c.want {
			t.Errorf("SameModel(%q, %q) = %v, want %v", c.requested, c.served, got, c.want)
		}
	}
}
