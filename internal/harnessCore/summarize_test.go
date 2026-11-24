package harnessCore

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// summaryServer answers every request with reply and records the decoded
// request body and its Authorization header.
func summaryServer(t *testing.T, urlVar *string, reply string) (*map[string]any, *string) {
	t.Helper()

	body := new(map[string]any)
	auth := new(string)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(raw, body); err != nil {
			t.Errorf("decode request: %v\n%s", err, raw)
		}
		*auth = r.Header.Get("Authorization")
		_, _ = io.WriteString(w, reply)
	}))
	t.Cleanup(srv.Close)

	old := *urlVar
	*urlVar = srv.URL
	t.Cleanup(func() { *urlVar = old })

	return body, auth
}

// The summary request carries only the system prompt and the one user
// message, advertises no tools and asks for no JSON format, on every
// provider, and comes back as trimmed text.
func TestSummarizeSendsAPlainRequest(t *testing.T) {
	stubOpenRouterAuth(t, "secret")

	cases := []struct {
		provider string
		urlVar   *string
		reply    string
		auth     string
	}{
		{"Ollama", &ollamaChatURL, `{"message":{"role":"assistant","content":"  the summary \n"}}`, ""},
		{"vLLM", &vLLMChatURL, `{"choices":[{"message":{"role":"assistant","content":"the summary"}}]}`, ""},
		{"Openrouter", &openRouterChatURL, `{"choices":[{"message":{"role":"assistant","content":"the summary"}}]}`, "Bearer secret"},
	}

	for _, tc := range cases {
		t.Run(tc.provider, func(t *testing.T) {
			body, auth := summaryServer(t, tc.urlVar, tc.reply)

			got, err := Summarize(context.Background(), tc.provider, "m", "SYSTEM", "PROMPT")
			if err != nil || got != "the summary" {
				t.Fatalf("Summarize = (%q, %v), want the trimmed summary", got, err)
			}

			for _, key := range []string{"tools", "tool_choice", "format", "response_format"} {
				if _, ok := (*body)[key]; ok {
					t.Fatalf("request has %q, want a plain chat request: %v", key, *body)
				}
			}
			if stream, ok := (*body)["stream"].(bool); !ok || stream {
				t.Fatalf("request stream = %v, want false", (*body)["stream"])
			}

			messages, _ := (*body)["messages"].([]any)
			if len(messages) != 2 {
				t.Fatalf("request messages = %v, want system and user", messages)
			}
			for i, want := range [][2]string{{"system", "SYSTEM"}, {"user", "PROMPT"}} {
				msg, _ := messages[i].(map[string]any)
				if msg["role"] != want[0] || msg["content"] != want[1] {
					t.Fatalf("message %d = %v, want %s %q", i, msg, want[0], want[1])
				}
			}

			if *auth != tc.auth {
				t.Fatalf("Authorization = %q, want %q", *auth, tc.auth)
			}
		})
	}
}

func TestSummarizeRejectsEmptyAndUnknown(t *testing.T) {
	summaryServer(t, &ollamaChatURL, `{"message":{"role":"assistant","content":"   "}}`)
	if _, err := Summarize(context.Background(), "Ollama", "m", "s", "p"); !errors.Is(err, ErrEmptyFinalAnswer) {
		t.Fatalf("blank summary error = %v, want ErrEmptyFinalAnswer", err)
	}

	summaryServer(t, &vLLMChatURL, `{"choices":[]}`)
	if _, err := Summarize(context.Background(), "vLLM", "m", "s", "p"); !errors.Is(err, ErrNoChoices) {
		t.Fatalf("no choices error = %v, want ErrNoChoices", err)
	}

	if _, err := Summarize(context.Background(), "Anthropic", "m", "s", "p"); err == nil || !strings.Contains(err.Error(), "unsupported provider") {
		t.Fatalf("unknown provider error = %v", err)
	}
}
