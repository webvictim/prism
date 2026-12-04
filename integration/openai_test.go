//go:build !windows

package integration

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func chatRequest(model string) map[string]any {
	return map[string]any{
		"model":      model,
		"max_tokens": 64,
		"messages":   []any{map[string]any{"role": "user", "content": "hi"}},
	}
}

func TestOpenAI(t *testing.T) {
	e := newEnv(t)
	e.up()

	t.Run("chat/completions is translated for a Responses model", func(t *testing.T) {
		resp, body := e.post("/v1/chat/completions", chatRequest("gpt-6-luna"))
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status %d: %s", resp.StatusCode, body)
		}
		var reply struct {
			Object  string `json:"object"`
			Choices []struct {
				Message struct {
					Content string `json:"content"`
				} `json:"message"`
			} `json:"choices"`
		}
		if err := json.Unmarshal(body, &reply); err != nil || reply.Object != "chat.completion" ||
			len(reply.Choices) != 1 || reply.Choices[0].Message.Content != "hello from responses" {
			t.Fatalf("reply isn't the translated chat completion: %s", body)
		}
		if got := e.gw.last(t, "/v1/responses").Body; got["max_output_tokens"] != float64(64) {
			t.Errorf("translated request = %v, want max_tokens as max_output_tokens", got)
		}
		e.logLine("POST /v1/chat/completions [-> /v1/responses] 200", "model=gpt-6-luna", "cache_read=4")
	})

	t.Run("a chat-only model is learned and relayed natively", func(t *testing.T) {
		resp, body := e.post("/v1/chat/completions", chatRequest("moonshotai.kimi-k2.5"))
		if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "hello from chat") {
			t.Fatalf("status %d: %s", resp.StatusCode, body)
		}
		got := e.gw.last(t, "/v1/chat/completions").Body
		// Kimi and GLM ignore max_tokens there.
		if got["max_completion_tokens"] != float64(64) || got["max_tokens"] != nil {
			t.Errorf("native relay = %v, want max_tokens sent as max_completion_tokens", got)
		}
		// Learned: the next request goes straight to the native route.
		before := len(e.gw.Requests())
		if resp, body := e.post("/v1/chat/completions", chatRequest("moonshotai.kimi-k2.5")); resp.StatusCode != http.StatusOK {
			t.Fatalf("second request: status %d: %s", resp.StatusCode, body)
		}
		if got := e.gw.Requests()[before:]; len(got) != 1 || got[0].Path != "/v1/chat/completions" {
			t.Errorf("second request reached the gateway as %v, want one native request", paths(got))
		}
	})

	t.Run("a refused parameter is dropped and retried", func(t *testing.T) {
		req := chatRequest("gpt-6.1-sol")
		req["temperature"] = 0.2
		resp, body := e.post("/v1/chat/completions", req)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status %d: %s", resp.StatusCode, body)
		}
		if got := e.gw.last(t, "/v1/responses").Body; got["temperature"] != nil {
			t.Errorf("retry still carried temperature: %v", got)
		}
	})

	t.Run("tools for a Responses model are pointed at /v1/responses", func(t *testing.T) {
		req := chatRequest("gpt-6-luna")
		req["tools"] = []any{map[string]any{"type": "function", "function": map[string]any{"name": "f"}}}
		resp, body := e.post("/v1/chat/completions", req)
		if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), "/v1/responses") {
			t.Fatalf("status %d, body %s: want a 400 naming /v1/responses", resp.StatusCode, body)
		}
	})

	t.Run("a Responses request passes byte for byte", func(t *testing.T) {
		sent := map[string]any{"model": "gpt-6-luna", "input": "hi", "stream": true, "reasoning": map[string]any{"effort": "high"}}
		resp, body := e.post("/v1/responses", sent)
		if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "response.completed") {
			t.Fatalf("status %d: %s", resp.StatusCode, body)
		}
		want, _ := json.Marshal(sent)
		if got := e.gw.last(t, "/v1/responses").Raw; !bytes.Equal(got, want) {
			t.Errorf("gateway got %s, want the client's bytes %s", got, want)
		}
		e.logLine("POST /v1/responses 200", "model=gpt-6-luna", "in=20", "out=7", "cache_read=4")
	})

	t.Run("an endpoint the gateway doesn't serve stays its 404", func(t *testing.T) {
		resp, err := http.Get(e.url("/v1/models"))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound || e.gw.last(t, "/v1/models").App != "openai" {
			t.Errorf("GET /v1/models: status %d, want the openai app's 404", resp.StatusCode)
		}
	})
}

// The router takes no credential, so it only answers what is local.
func TestRouterRefusesWhatIsntLocal(t *testing.T) {
	e := newEnv(t)
	e.up()

	for _, tc := range []struct {
		name   string
		header []string
		want   int
	}{
		{"a rebinding Host", []string{"Host", "evil.example.com"}, http.StatusForbidden},
		{"a web page's Origin", []string{"Origin", "https://evil.example.com"}, http.StatusForbidden},
		{"a container reaching the host", []string{"Host", "host.docker.internal:7331"}, http.StatusOK},
		{"a local web UI", []string{"Origin", "http://localhost:3000"}, http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := len(e.gw.Requests())
			resp, body := e.post("/v1/messages", claudeCodeRequest(), tc.header...)
			if resp.StatusCode != tc.want {
				t.Fatalf("status %d, want %d: %s", resp.StatusCode, tc.want, body)
			}
			if tc.want == http.StatusForbidden {
				if n := len(e.gw.Requests()); n != before {
					t.Error("a refused request reached the gateway")
				}
				e.logLine("router: refused POST /v1/messages", tc.header[1])
			}
		})
	}
}
