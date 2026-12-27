package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// redirectClient returns an *http.Client that sends every request to base,
// keeping the path, so the hardcoded localhost endpoints can be pointed at a
// test server without changing the provider source.
func redirectClient(base string) *http.Client {
	return &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			clone := req.Clone(req.Context())
			clone.URL.Scheme = "http"
			clone.URL.Host = base[len("http://"):]
			return http.DefaultTransport.RoundTrip(clone)
		}),
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// stubProvider points one package-level client at a test server for the
// duration of a test and restores it afterwards.
func stubProvider(t *testing.T, client **http.Client, handler http.HandlerFunc) {
	t.Helper()

	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)

	old := *client
	*client = redirectClient(srv.URL)
	t.Cleanup(func() { *client = old })
}

func TestOllamaGetModelData(t *testing.T) {
	stubProvider(t, &ollamaClient, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/tags" {
			t.Errorf("unexpected path %q", r.URL.Path)
		}
		fmt.Fprint(w, `{"models":[{"name":"llama3:8b"},{"name":"qwen2.5:7b"}]}`)
	})

	models, err := OllamaGetModelData(context.Background())
	if err != nil {
		t.Fatalf("OllamaGetModelData: %v", err)
	}
	if len(models) != 2 || models[0] != "llama3:8b" || models[1] != "qwen2.5:7b" {
		t.Fatalf("unexpected models: %v", models)
	}
}

func TestOllamaGetModelDataNoModels(t *testing.T) {
	stubProvider(t, &ollamaClient, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"models":[]}`)
	})

	if _, err := OllamaGetModelData(context.Background()); err == nil {
		t.Fatal("empty model list should error")
	}
}

func TestOllamaGetModelDataNeedsKey(t *testing.T) {
	stubProvider(t, &ollamaClient, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	})

	if _, err := OllamaGetModelData(context.Background()); !errors.Is(err, ErrNeedsKey) {
		t.Fatalf("want ErrNeedsKey, got %v", err)
	}
}

func TestOllamaGetModelDataUnexpectedStatus(t *testing.T) {
	stubProvider(t, &ollamaClient, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTeapot)
	})

	if _, err := OllamaGetModelData(context.Background()); err == nil {
		t.Fatal("non-OK status should error")
	}
}

func TestOllamaGetModelMetaData(t *testing.T) {
	stubProvider(t, &ollamaClient, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/show" {
			t.Errorf("unexpected path %q", r.URL.Path)
		}
		fmt.Fprint(w, `{"capabilities":["tools","completion"],"model_info":{"llama.context_length":8192}}`)
	})

	meta, err := OllamaGetModelMetaData(context.Background(), "llama3:8b")
	if err != nil {
		t.Fatalf("OllamaGetModelMetaData: %v", err)
	}
	if len(meta.Capabilities) != 2 || meta.Capabilities[0] != "tools" {
		t.Fatalf("unexpected capabilities: %v", meta.Capabilities)
	}
	if got := meta.ModelInfo["llama.context_length"]; got != float64(8192) {
		t.Fatalf("model_info context_length = %v, want 8192", got)
	}
}

func TestOllamaGetModelMetaDataNonOK(t *testing.T) {
	stubProvider(t, &ollamaClient, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	})

	if _, err := OllamaGetModelMetaData(context.Background(), "missing"); err == nil {
		t.Fatal("non-OK status should error")
	}
}

// ContextLength reads /api/ps's context_length for the exact running model
// name. A missing model or an /api/ps failure falls back to zero.
func TestOllamaContextLength(t *testing.T) {
	cases := []struct {
		name   string
		model  string
		status int
		body   string
		want   int
	}{
		{"matching model", "llama3:8b", http.StatusOK, `{"models":[{"name":"llama3:8b","context_length":8192}]}`, 8192},
		{"different model", "llama3:8b", http.StatusOK, `{"models":[{"name":"other:7b","context_length":4096}]}`, 0},
		{"empty list", "llama3:8b", http.StatusOK, `{"models":[]}`, 0},
		{"server error", "llama3:8b", http.StatusInternalServerError, "boom", 0},
		{"malformed body", "llama3:8b", http.StatusOK, "not json", 0},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stubProvider(t, &ollamaClient, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/ps" {
					t.Errorf("unexpected path %q", r.URL.Path)
				}

				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
			})

			got := (OllamaShowResponse{}).ContextLength(context.Background(), tc.model)
			if got != tc.want {
				t.Fatalf("got %d, want %d", got, tc.want)
			}
		})
	}
}

func TestOllamaContextLengthLoadsThenFetches(t *testing.T) {
	stubProvider(t, &ollamaModelLoader, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/chat" {
			t.Errorf("unexpected path %q", r.URL.Path)
		}
		fmt.Fprint(w, `{"done_reason":"load"}`)
	})
	stubProvider(t, &ollamaClient, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/ps" {
			t.Errorf("unexpected path %q", r.URL.Path)
		}
		fmt.Fprint(w, `{"models":[{"name":"llama3:8b","context_length":8192}]}`)
	})

	got, err := OllamaContextLength(context.Background(), "llama3:8b")
	if err != nil {
		t.Fatalf("OllamaContextLength: %v", err)
	}
	if got != 8192 {
		t.Fatalf("got %d, want 8192", got)
	}
}

func TestOllamaContextLengthLoadFails(t *testing.T) {
	stubProvider(t, &ollamaModelLoader, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		fmt.Fprint(w, `{"error":"model not found"}`)
	})

	if _, err := OllamaContextLength(context.Background(), "llama3:8b"); err == nil {
		t.Fatal("want error when load fails")
	}
}

func TestOllamaLoadModel(t *testing.T) {
	stubProvider(t, &ollamaModelLoader, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("method = %s, want POST", r.Method)
		}
		if r.URL.Path != "/api/chat" {
			t.Errorf("path = %q, want /api/chat", r.URL.Path)
		}

		var payload struct {
			Model     string `json:"model"`
			Messages  []any  `json:"messages"`
			Stream    bool   `json:"stream"`
			KeepAlive string `json:"keep_alive"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Errorf("decode request: %v", err)
			return
		}

		if payload.Model != "llama3:8b" {
			t.Errorf("model = %q, want llama3:8b", payload.Model)
		}
		if len(payload.Messages) != 0 {
			t.Errorf("messages = %d, want 0", len(payload.Messages))
		}
		if payload.Stream {
			t.Error("stream = true, want false")
		}
		if payload.KeepAlive != "5m" {
			t.Errorf("keep_alive = %q, want 5m", payload.KeepAlive)
		}

		fmt.Fprint(w, `{"done_reason":"load"}`)
	})

	if err := OllamaLoadModel(context.Background(), "llama3:8b"); err != nil {
		t.Fatalf("OllamaLoadModel: %v", err)
	}
}

func TestOllamaLoadModelErrors(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		want   string
	}{
		{"json error status", http.StatusInternalServerError, `{"error":"model not found"}`, "model not found"},
		{"error field on success", http.StatusOK, `{"error":"failed to load model"}`, "failed to load model"},
		{"non-json error status", http.StatusBadGateway, "upstream unavailable", "upstream unavailable"},
		{"malformed success body", http.StatusOK, "not json", "decode ollama load response"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stubProvider(t, &ollamaModelLoader, func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
			})

			err := OllamaLoadModel(context.Background(), "llama3:8b")
			if err == nil {
				t.Fatal("want error, got nil")
			}
			if tc.want != "" && !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %q, want it to contain %q", err, tc.want)
			}
		})
	}
}

func TestVLLMGetModelData(t *testing.T) {
	stubProvider(t, &vllmClient, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"data":[{"id":"meta-llama/Llama-3-8B"}]}`)
	})

	name, err := VLLMGetModelData(context.Background())
	if err != nil {
		t.Fatalf("VLLMGetModelData: %v", err)
	}
	if name != "meta-llama/Llama-3-8B" {
		t.Fatalf("got %q", name)
	}
}

func TestVLLMGetModelDataNoModel(t *testing.T) {
	stubProvider(t, &vllmClient, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"data":[]}`)
	})

	if _, err := VLLMGetModelData(context.Background()); err == nil {
		t.Fatal("empty model list should error")
	}
}

func TestVLLMGetModelDataNeedsKey(t *testing.T) {
	stubProvider(t, &vllmClient, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	})

	if _, err := VLLMGetModelData(context.Background()); !errors.Is(err, ErrNeedsKey) {
		t.Fatalf("want ErrNeedsKey, got %v", err)
	}
}

func TestVLLMGetModelContextLength(t *testing.T) {
	cases := []struct {
		name string
		body string
		want int
	}{
		{"top level", `{"data":[{"id":"m","max_model_len":32768}]}`, 32768},
		{"nested model_info", `{"data":[{"id":"m","model_info":{"max_model_len":16384}}]}`, 16384},
		{"unreported", `{"data":[{"id":"m"}]}`, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stubProvider(t, &vllmClient, func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprint(w, tc.body)
			})
			got, err := VLLMGetModelContextLength(context.Background())
			if err != nil {
				t.Fatalf("VLLMGetModelContextLength: %v", err)
			}
			if got != tc.want {
				t.Fatalf("got %d, want %d", got, tc.want)
			}
		})
	}
}

func TestVLLMGetModelContextLengthNoModel(t *testing.T) {
	stubProvider(t, &vllmClient, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"data":[]}`)
	})

	if _, err := VLLMGetModelContextLength(context.Background()); err == nil {
		t.Fatal("no model loaded should error")
	}
}

// A 200 whose reply contains a structured call to the probe tool proves native
// tool calling works. A 200 with no tool_calls means the envelope fallback.
func TestVLLMRunSmokeTestNativeAndFallback(t *testing.T) {
	cases := []struct {
		name string
		body string
		want bool
	}{
		{"native tool call", `{"choices":[{"message":{"tool_calls":[{"function":{"name":"get_test_value"}}]}}]}`, true},
		{"no tool call", `{"choices":[{"message":{"content":"hello"}}]}`, false},
		{"empty choices", `{"choices":[]}`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stubProvider(t, &vllmClient, func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprint(w, tc.body)
			})
			got, err := VLLMRunSmokeTest(context.Background(), "m")
			if err != nil {
				t.Fatalf("VLLMRunSmokeTest: %v", err)
			}
			if got != tc.want {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

// The specific "tool calling not configured" 400 downgrades to the envelope
// path (false, nil), while any other 400 is a real error.
func TestVLLMRunSmokeTestBadRequests(t *testing.T) {
	cases := []struct {
		name    string
		body    string
		wantErr bool
	}{
		{
			"tool choice disabled",
			`{"error":{"message":"requires --enable-auto-tool-choice and --tool-call-parser"}}`,
			false,
		},
		{
			"unrelated 400",
			`{"error":{"message":"context length exceeded"}}`,
			true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stubProvider(t, &vllmClient, func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusBadRequest)
				fmt.Fprint(w, tc.body)
			})
			ok, err := VLLMRunSmokeTest(context.Background(), "m")
			if tc.wantErr && err == nil {
				t.Fatal("want error, got nil")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("want downgrade with nil error, got %v", err)
			}
			if ok {
				t.Fatal("a 400 can never mean native tool calling")
			}
		})
	}
}

func TestVLLMRunSmokeTestNeedsKey(t *testing.T) {
	stubProvider(t, &vllmClient, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	})

	if _, err := VLLMRunSmokeTest(context.Background(), "m"); !errors.Is(err, ErrNeedsKey) {
		t.Fatalf("want ErrNeedsKey, got %v", err)
	}
}

func TestVLLMRunSmokeTestMalformedRequest(t *testing.T) {
	stubProvider(t, &vllmClient, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnprocessableEntity)
		fmt.Fprint(w, "bad request")
	})

	if _, err := VLLMRunSmokeTest(context.Background(), "m"); err == nil {
		t.Fatal("422 should error")
	}
}

func TestVLLMRunSmokeTestUnexpectedStatus(t *testing.T) {
	stubProvider(t, &vllmClient, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		fmt.Fprint(w, "boom")
	})

	if _, err := VLLMRunSmokeTest(context.Background(), "m"); err == nil {
		t.Fatal("5xx should error, not silently downgrade")
	}
}

// Provider calls on the /model path honor the caller's context, so leaving the
// TUI aborts an in-flight load or probe instead of waiting for the client
// timeout.
func TestModelProviderCallsHonorContext(t *testing.T) {
	cases := []struct {
		name   string
		client **http.Client
		call   func(context.Context) error
	}{
		{
			name:   "ollama load",
			client: &ollamaModelLoader,
			call: func(ctx context.Context) error {
				return OllamaLoadModel(ctx, "llama3:8b")
			},
		},
		{
			name:   "ollama tags",
			client: &ollamaClient,
			call: func(ctx context.Context) error {
				_, err := OllamaGetModelData(ctx)
				return err
			},
		},
		{
			name:   "vllm models",
			client: &vllmClient,
			call: func(ctx context.Context) error {
				_, err := VLLMGetModelData(ctx)
				return err
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			started := make(chan struct{})
			release := make(chan struct{})

			stubProvider(t, tc.client, func(w http.ResponseWriter, r *http.Request) {
				// The server only starts its disconnect-detecting background
				// read after the request body is fully consumed. Drain it
				// first, or the handler never observes the cancellation.
				_, _ = io.Copy(io.Discard, r.Body)
				close(started)

				select {
				case <-r.Context().Done():
				case <-release:
				}
			})
			// Cleanups run LIFO: release the handler before stubProvider's
			// srv.Close, which would otherwise wait forever.
			t.Cleanup(func() { close(release) })

			ctx, cancel := context.WithCancel(context.Background())
			resultErr := make(chan error, 1)
			go func() { resultErr <- tc.call(ctx) }()

			select {
			case <-started:
			case <-time.After(10 * time.Second):
				t.Fatal("fake server never saw the request")
			}

			cancel()

			select {
			case err := <-resultErr:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("call err = %v, want context.Canceled", err)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("call did not return after cancellation")
			}
		})
	}
}

// A key without credits must not start on a model it cannot pay for.
func TestOpenRouterStartsOnAModelTheKeyCanUse(t *testing.T) {
	catalog := `{"data": [
		{"id": "paid", "supported_parameters": ["tools"], "pricing": {"prompt": "0.000001", "completion": "0.000002"}},
		{"id": "free-no-tools", "pricing": {"prompt": "0", "completion": "0"}},
		{"id": "free-only-tool-calls", "supported_parameters": ["tool_choice", "tools"], "pricing": {"prompt": "0", "completion": "0"}},
		{"id": "free", "supported_parameters": ["max_tokens", "tools"], "pricing": {"prompt": "0", "completion": "0"}}
	]}`

	for _, tc := range []struct{ key, want string }{
		{`{"data": {"is_free_tier": true}}`, "free"},
		{`{"data": {"is_free_tier": false}}`, "paid"},
		{`{}`, "paid"},
	} {
		stubProvider(t, &globalRemoteClient, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/v1/key" {
				_, _ = io.WriteString(w, tc.key)
				return
			}
			_, _ = io.WriteString(w, catalog)
		})

		model, err := ValidateOpenRouterKey("sk")
		if err != nil {
			t.Fatal(err)
		}
		if model.ID != tc.want {
			t.Errorf("key %s starts on %s, want %s", tc.key, model.ID, tc.want)
		}
	}
}
