package scrub

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func openaiPOST(t *testing.T, body string) map[string]any {
	t.Helper()
	var gotBody map[string]any
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		json.Unmarshal(b, &gotBody)
	})
	handler := OpenAIMiddleware(next, testLogger, false)

	req := httptest.NewRequest("POST", "/v1/chat/completions", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	handler.ServeHTTP(httptest.NewRecorder(), req)
	return gotBody
}

func TestOpenAIStripsAuthHeaders(t *testing.T) {
	var gotHeaders http.Header
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHeaders = r.Header
	})
	handler := OpenAIMiddleware(next, testLogger, false)

	req := httptest.NewRequest("GET", "/v1/chat/completions", nil)
	req.Header.Set("Authorization", "Bearer sk-secret")
	req.Header.Set("X-Api-Key", "sk-secret")
	handler.ServeHTTP(httptest.NewRecorder(), req)

	if gotHeaders.Get("Authorization") != "" {
		t.Error("Authorization header was not stripped")
	}
	if gotHeaders.Get("X-Api-Key") != "" {
		t.Error("X-Api-Key header was not stripped")
	}
}

// Temperature and other per-model parameter quirks are no longer handled
// here: internal/chatcompat discovers them from the gateway's error
// message, so no model names live in prism. A non-default temperature
// must therefore pass through untouched.
func TestOpenAIPassesTemperatureThrough(t *testing.T) {
	gotBody := openaiPOST(t, `{"model":"some-model","messages":[],"temperature":0}`)
	temp, ok := gotBody["temperature"].(float64)
	if !ok || temp != 0 {
		t.Errorf("temperature = %v (ok=%v), want 0 passed through", gotBody["temperature"], ok)
	}
}

// responsesPOST sends body to /v1/responses and returns what reached
// downstream, raw, so byte-for-byte passthrough can be checked.
func responsesPOST(t *testing.T, body string) []byte {
	t.Helper()
	var got []byte
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got, _ = io.ReadAll(r.Body)
		if r.ContentLength != int64(len(got)) {
			t.Errorf("ContentLength = %d, want %d", r.ContentLength, len(got))
		}
	})
	req := httptest.NewRequest("POST", "/v1/responses", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	OpenAIMiddleware(next, testLogger, false).ServeHTTP(httptest.NewRecorder(), req)
	return got
}

func TestOpenAIResponsesUntouchedByDefault(t *testing.T) {
	// No openai_strip_* config: Responses bodies pass byte-for-byte.
	body := `{"model":"m",  "input":"hi","max_tokens":5,"tools":[{"type":"web_search"}]}`
	if got := responsesPOST(t, body); string(got) != body {
		t.Errorf("body modified:\n got: %s\nwant: %s", got, body)
	}
}

func TestOpenAIResponsesStripsConfigured(t *testing.T) {
	SetExtra(Extra{OpenAIFields: []string{"speed"}, OpenAIToolTypes: []string{"web_search"}})
	t.Cleanup(func() { SetExtra(Extra{}) })

	var gotBody map[string]any
	raw := responsesPOST(t, `{"model":"m","input":"hi","speed":"fast","max_tokens":5,
		"tools":[{"type":"function","name":"Bash"},{"type":"web_search_preview"}],
		"tool_choice":{"type":"web_search_preview"}}`)
	if err := json.Unmarshal(raw, &gotBody); err != nil {
		t.Fatal(err)
	}
	if _, ok := gotBody["speed"]; ok {
		t.Error("speed was not stripped")
	}
	if _, ok := gotBody["max_tokens"]; !ok {
		t.Error("max_tokens was renamed on /v1/responses")
	}
	tools, _ := gotBody["tools"].([]any)
	if len(tools) != 1 || tools[0].(map[string]any)["name"] != "Bash" {
		t.Errorf("tools = %v, want only Bash", gotBody["tools"])
	}
	if _, ok := gotBody["tool_choice"]; ok {
		t.Error("tool_choice selecting the removed hosted tool was kept")
	}
}

// A configured strip list makes prism re-encode the body, which must not
// round an integer above 2^53.
func TestOpenAIKeepsLargeIntegers(t *testing.T) {
	SetExtra(Extra{OpenAIFields: []string{"speed"}})
	t.Cleanup(func() { SetExtra(Extra{}) })

	raw := responsesPOST(t, `{"model":"m","input":"hi","speed":"fast","seed":1790000000000000123}`)
	if bytes.Contains(raw, []byte("speed")) || !bytes.Contains(raw, []byte(`"seed":1790000000000000123`)) {
		t.Errorf("body = %s, want speed stripped and seed intact", raw)
	}
}

func TestOpenAIChatStripsConfiguredFields(t *testing.T) {
	SetExtra(Extra{OpenAIFields: []string{"speed"}})
	t.Cleanup(func() { SetExtra(Extra{}) })

	gotBody := openaiPOST(t, `{"model":"m","messages":[],"speed":"fast"}`)
	if _, ok := gotBody["speed"]; ok {
		t.Error("speed was not stripped")
	}
}
