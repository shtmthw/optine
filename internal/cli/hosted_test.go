package cli

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/shtmthw/optine/internal/provider"
)

// /remote on OpenAI or Anthropic checks the key, asks for a model and starts
// a session on it with the model's own window.
func TestRemoteStartsOnAHostedProvider(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get("Anthropic-Version") != "" {
			fmt.Fprint(w, `{"has_more":false,"data":[{"id":"claude-new","lifecycle":"active","max_input_tokens":1000000,"max_tokens":128000},{"id":"claude-old","lifecycle":"active","max_input_tokens":200000,"max_tokens":64000}]}`)
			return
		}
		fmt.Fprint(w, `{"data":[{"id":"gpt-5.6-sol","created":2},{"id":"gpt-5.4-mini","created":1}]}`)
	}))
	defer srv.Close()

	oldOpenAI, oldAnthropic, oldRun := provider.OpenAIBaseURL, provider.AnthropicBaseURL, runSession
	provider.OpenAIBaseURL, provider.AnthropicBaseURL = srv.URL, srv.URL
	defer func() {
		provider.OpenAIBaseURL, provider.AnthropicBaseURL, runSession = oldOpenAI, oldAnthropic, oldRun
	}()

	var started string
	runSession = func(providerName, modelName string, native bool, limit int, uid string, fromCLI, localOnly bool) error {
		started = fmt.Sprint(providerName, " ", modelName, " ", native, " ", limit, " ", localOnly)
		return nil
	}

	freshAuth(t)
	if err := filterModelProviderAvailability(reader("")); err == nil {
		t.Fatal("/remote started with no key saved")
	}
	for _, name := range []string{"OpenAI", "Anthropic"} {
		if err := saveConnection(name, "key"); err != nil {
			t.Fatal(err)
		}
	}

	// The providers are listed by name: 1 is Anthropic, 2 is OpenAI. Then the
	// model is picked.
	for input, want := range map[string]string{
		"1\n2\n": "Anthropic claude-old true 200000 false",
		"2\n1\n": "OpenAI gpt-5.6-sol true 922000 false",
	} {
		if err := filterModelProviderAvailability(reader(input)); err != nil {
			t.Fatalf("input %q: %v", input, err)
		}
		if started != want {
			t.Errorf("input %s started %q, want %q", strings.ReplaceAll(input, "\n", " "), started, want)
		}
	}
	if err := checkProviderAvailability("Anthropic", "claude-new"); err != nil {
		t.Errorf("resuming an Anthropic session: %v", err)
	}
}
