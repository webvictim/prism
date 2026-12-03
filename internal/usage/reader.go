package usage

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"time"
)

// Load reads usage records from the relevant monthly JSONL files,
// returning only those with a timestamp at or after `since`. If since
// is zero, all records from all files are returned.
func Load(dir string, since time.Time) ([]Record, error) {
	paths, err := FilesForRange(dir, since)
	if err != nil {
		return nil, err
	}

	var records []Record
	for _, path := range paths {
		recs, err := loadFile(path, since)
		if err != nil {
			return nil, err
		}
		records = append(records, recs...)
	}
	return records, nil
}

func loadFile(path string, since time.Time) ([]Record, error) {
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()

	var records []Record
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 256*1024), 1024*1024)
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 || olderThan(line, since) {
			continue
		}
		var r Record
		if err := json.Unmarshal(line, &r); err != nil {
			continue
		}
		if !since.IsZero() && r.Timestamp.Before(since) {
			continue
		}
		records = append(records, r)
	}
	return records, scanner.Err()
}

// tsPrefix is how every line the Writer writes starts: ts is Record's
// first field.
var tsPrefix = []byte(`{"ts":"`)

// olderThan reports whether line's timestamp, read from its prefix without
// decoding the rest, is before since. A line whose prefix doesn't parse
// reports false, and is decoded and filtered as a whole.
func olderThan(line []byte, since time.Time) bool {
	if since.IsZero() || !bytes.HasPrefix(line, tsPrefix) {
		return false
	}
	rest := line[len(tsPrefix):]
	end := bytes.IndexByte(rest, '"')
	if end < 0 {
		return false
	}
	ts, err := time.Parse(time.RFC3339Nano, string(rest[:end]))
	return err == nil && ts.Before(since)
}

// ModelSummary aggregates token usage for a single model.
type ModelSummary struct {
	Model        string
	Backend      string
	Requests     int
	InputTokens  int64
	OutputTokens int64
	CacheRead    int64
	CacheCreate  int64
}

// Summary aggregates records by model+backend.
func Summary(records []Record) []ModelSummary {
	type key struct{ model, backend string }
	m := make(map[key]*ModelSummary)
	for _, r := range records {
		k := key{r.Model, r.Backend}
		s, ok := m[k]
		if !ok {
			s = &ModelSummary{Model: r.Model, Backend: r.Backend}
			m[k] = s
		}
		s.Requests++
		s.InputTokens += r.InputTokens
		s.OutputTokens += r.OutputTokens
		s.CacheRead += r.CacheRead
		s.CacheCreate += r.CacheCreate
	}
	result := make([]ModelSummary, 0, len(m))
	for _, s := range m {
		result = append(result, *s)
	}
	sort.Slice(result, func(i, j int) bool {
		ti := result[i].InputTokens + result[i].OutputTokens
		tj := result[j].InputTokens + result[j].OutputTokens
		return ti > tj
	})
	return result
}

// SubstitutionSummary counts the requests the gateway served with a
// model other than the one asked for.
type SubstitutionSummary struct {
	Requested string
	Served    string
	Backend   string
	Requests  int
}

// Substitutions aggregates records whose served model differed from the
// requested one, commonest first.
//
// Records carry RequestedModel only when it differed, so an empty field
// is the ordinary case rather than missing data — no record without one
// is a substitution.
func Substitutions(records []Record) []SubstitutionSummary {
	type key struct{ requested, served, backend string }
	m := make(map[key]*SubstitutionSummary)
	for _, r := range records {
		if r.RequestedModel == "" || r.Model == "" || SameModel(r.RequestedModel, r.Model) {
			continue
		}
		k := key{r.RequestedModel, r.Model, r.Backend}
		s, ok := m[k]
		if !ok {
			s = &SubstitutionSummary{Requested: r.RequestedModel, Served: r.Model, Backend: r.Backend}
			m[k] = s
		}
		s.Requests++
	}
	result := make([]SubstitutionSummary, 0, len(m))
	for _, s := range m {
		result = append(result, *s)
	}
	// Commonest first, then by name so equal counts keep a stable order.
	sort.Slice(result, func(i, j int) bool {
		if result[i].Requests != result[j].Requests {
			return result[i].Requests > result[j].Requests
		}
		if result[i].Requested != result[j].Requested {
			return result[i].Requested < result[j].Requested
		}
		return result[i].Served < result[j].Served
	})
	return result
}

// ProxySummary aggregates token usage for a single proxy.
type ProxySummary struct {
	Proxy        string
	Requests     int
	InputTokens  int64
	OutputTokens int64
}

// SummaryByProxy aggregates records by proxy.
func SummaryByProxy(records []Record) []ProxySummary {
	m := make(map[string]*ProxySummary)
	for _, r := range records {
		p := r.Proxy
		if p == "" {
			p = "(unknown)"
		}
		s, ok := m[p]
		if !ok {
			s = &ProxySummary{Proxy: p}
			m[p] = s
		}
		s.Requests++
		s.InputTokens += r.InputTokens
		s.OutputTokens += r.OutputTokens
	}
	result := make([]ProxySummary, 0, len(m))
	for _, s := range m {
		result = append(result, *s)
	}
	sort.Slice(result, func(i, j int) bool {
		ti := result[i].InputTokens + result[i].OutputTokens
		tj := result[j].InputTokens + result[j].OutputTokens
		return ti > tj
	})
	return result
}

// FormatTokens returns a human-friendly token count (e.g. "1.2M", "45.3k", "890").
func FormatTokens(n int64) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1_000_000)
	case n >= 1_000:
		return fmt.Sprintf("%.1fk", float64(n)/1_000)
	default:
		return fmt.Sprintf("%d", n)
	}
}
