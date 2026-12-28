package cli

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

// localServers answers for Ollama and vLLM on their fixed addresses.
type localServers map[string]string

func (s localServers) RoundTrip(r *http.Request) (*http.Response, error) {
	body, ok := s[r.URL.Host+r.URL.Path]
	if !ok {
		return nil, fmt.Errorf("nothing at %s%s", r.URL.Host, r.URL.Path)
	}
	return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}, Request: r}, nil
}

// serve makes the servers reachable and returns what the next session starts on.
func serve(t *testing.T, servers localServers) *string {
	t.Helper()
	oldTransport, oldRun := http.DefaultTransport, runSession
	t.Cleanup(func() { http.DefaultTransport, runSession = oldTransport, oldRun })
	http.DefaultTransport = servers

	started := new(string)
	runSession = func(providerName, modelName string, native bool, limit int, _ string, _, localOnly bool) error {
		*started = fmt.Sprint(providerName, " ", modelName, " ", native, " ", limit, " ", localOnly)
		return nil
	}
	return started
}

var sharedVLLM = localServers{
	"localhost:8000/v1/models":           `{"data":[{"id":"shared","max_model_len":32768}]}`,
	"localhost:8000/v1/chat/completions": `{"choices":[{"message":{"role":"assistant","tool_calls":[{"id":"1","type":"function","function":{"name":"get_test_value","arguments":"{\"key\":\"probe\"}"}}]}}]}`,
}

// On a machine that comes with a model, /remote needs no key. A saved key
// still comes first.
func TestRemoteUsesTheSharedModel(t *testing.T) {
	started := serve(t, sharedVLLM)
	freshAuth(t)

	if err := filterModelProviderAvailability(reader("")); err == nil || *started != "" {
		t.Fatalf("without %s: %v, started %q", sharedModelEnv, err, *started)
	}

	t.Setenv(sharedModelEnv, "1")
	if err := filterModelProviderAvailability(reader("")); err != nil {
		t.Fatal(err)
	}
	if want := "vLLM shared true 32768 false"; *started != want {
		t.Errorf("/remote started %q, want %q", *started, want)
	}

	// A search key is no model, so it changes nothing.
	*started = ""
	if err := saveConnection("Tavily", "key"); err != nil {
		t.Fatal(err)
	}
	if err := filterModelProviderAvailability(reader("")); err != nil || *started == "" {
		t.Errorf("with only a search key: %v, started %q", err, *started)
	}

	*started = ""
	if err := saveConnection("OpenAI", "key"); err != nil {
		t.Fatal(err)
	}
	if err := filterModelProviderAvailability(reader("1\n")); err == nil || *started != "" {
		t.Errorf("/remote passed over a saved key: %v, started %q", err, *started)
	}
}

func TestLocalAsksForAModel(t *testing.T) {
	ollama := func(tags string) localServers {
		return localServers{
			"localhost:11434/api/tags": tags,
			"localhost:11434/api/show": `{"capabilities":["tools"]}`,
			"localhost:11434/api/chat": `{"done_reason":"load"}`,
			"localhost:11434/api/ps":   `{"models":[{"name":"one","context_length":4096},{"name":"two","context_length":8192}]}`,
		}
	}
	for name, c := range map[string]struct {
		shared      string
		servers     localServers
		input, want string
	}{
		"one Ollama model":          {"", ollama(`{"models":[{"name":"one"}]}`), "1\n1\n", "Ollama one true 4096 true"},
		"one Ollama model, shared":  {"1", ollama(`{"models":[{"name":"one"}]}`), "1\n", "Ollama one true 4096 true"},
		"two Ollama models, shared": {"1", ollama(`{"models":[{"name":"one"},{"name":"two"}]}`), "1\n2\n", "Ollama two true 8192 true"},
		"vLLM":                      {"", sharedVLLM, "2\n", "vLLM shared true 32768 true"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(sharedModelEnv, c.shared)
			started := serve(t, c.servers)
			if err := selectProvider(reader(c.input)); err != nil {
				t.Fatal(err)
			}
			if *started != c.want {
				t.Errorf("/local started %q, want %q", *started, c.want)
			}
		})
	}
}

func TestLocalStillAsksWithoutTheSwitch(t *testing.T) {
	started := serve(t, localServers{"localhost:11434/api/tags": `{"models":[{"name":"one"}]}`})
	if err := selectProvider(reader("1\n")); err == nil || *started != "" {
		t.Errorf("no model was picked, but: %v, started %q", err, *started)
	}
}
