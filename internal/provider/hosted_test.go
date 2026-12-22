package provider

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/shtmthw/optine/internal/harnessSession"
)

func TestOpenAIModelTable(t *testing.T) {
	levels := func(m HostedModel) string {
		var names []string
		for _, l := range m.Effort.Levels {
			names = append(names, string(l))
		}
		return strings.Join(names, " ")
	}

	for id, want := range map[string]struct {
		window int
		levels string
	}{
		"gpt-6.3-astra":    {922_000, "low medium high xhigh max"},
		"gpt-6.2-sol":      {922_000, "low medium high xhigh max"},
		"gpt-6.1-sol":      {922_000, "low medium high xhigh max"},
		"gpt-6.1-terra":    {922_000, "off low medium high xhigh max"},
		"gpt-5.6-luna":     {922_000, "off low medium high xhigh max"},
		"gpt-5.5":          {922_000, "off low medium high xhigh"},
		"gpt-5.5-pro":      {922_000, "medium high xhigh"},
		"gpt-5.4":          {922_000, "off low medium high xhigh"},
		"gpt-5.4-mini":     {272_000, "off low medium high xhigh"},
		"gpt-5.1":          {272_000, "off low medium high"},
		"gpt-4.1":          {1_014_808, ""},
		"gpt-7-new":        {272_000, "low medium high"},
		"gpt-10-far-ahead": {272_000, "low medium high"},
	} {
		m, ok := openAIModel(id)
		if !ok || m.ContextLength != want.window || levels(m) != want.levels || m.Reasoning != (want.levels != "") {
			t.Errorf("%s = %+v, %v; want %+v", id, m, ok, want)
		}
	}

	for _, id := range []string{
		"gpt-5.2-2025-12-11", "gpt-5-chat-latest", "gpt-realtime", "gpt-4o-audio-preview", "gpt-image-2", "gpt-4o-mini-tts",
		"gpt-5-search-api", "gpt-3.5-turbo", "gpt-4", "gpt-oss-120b", "text-embedding-3-large", "o3", "chat-latest", "whisper-1",
	} {
		if m, ok := openAIModel(id); ok {
			t.Errorf("%s is offered as %+v", id, m)
		}
	}
}

func hostedStub(t *testing.T, body string) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer good" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, body)
	}))
	oldOpenAI, oldAnthropic := OpenAIBaseURL, AnthropicBaseURL
	OpenAIBaseURL, AnthropicBaseURL = srv.URL, srv.URL
	t.Cleanup(func() {
		srv.Close()
		OpenAIBaseURL, AnthropicBaseURL = oldOpenAI, oldAnthropic
		hostedModels = map[string][]HostedModel{}
	})
}

func TestLoadOpenAIModels(t *testing.T) {
	hostedStub(t, `{"data":[{"id":"gpt-5.4","created":10},{"id":"whisper-1","created":99},{"id":"gpt-6.2-sol","created":30}]}`)

	models, err := LoadHostedModels(context.Background(), "OpenAI", "good")
	if err != nil || len(models) != 2 || models[0].ID != "gpt-6.2-sol" {
		t.Fatalf("models = %+v, %v; want the text models, newest first", models, err)
	}
	if _, err := LoadHostedModels(context.Background(), "OpenAI", "bad"); err == nil || !strings.Contains(err.Error(), "invalid OpenAI API key") {
		t.Fatalf("bad key: %v", err)
	}
	if support, err := EffortSupportFor(context.Background(), "OpenAI", "gpt-5.4"); err != nil || !support.Accepts(harnessSession.EffortOff) {
		t.Fatalf("support = %+v, %v", support, err)
	}
	if _, err := HostedModelInfo(context.Background(), "OpenAI", "gpt-1"); err == nil {
		t.Fatal("an unlisted model was found")
	}
}

func TestLoadAnthropicModels(t *testing.T) {
	yes, no := `{"supported":true}`, `{"supported":false}`
	model := func(id, lifecycle, disabled string) string {
		return fmt.Sprintf(`{"id":%q,"lifecycle":%q,"max_input_tokens":1000000,"max_tokens":128000,"capabilities":{
			"effort":{"supported":true,"low":%s,"medium":%s,"high":%s,"xhigh":%s,"max":%s},
			"thinking":{"supported":true,"types":{"adaptive":%s,"disabled":%s}}}}`, id, lifecycle, yes, yes, yes, no, yes, yes, disabled)
	}
	hostedStub(t, `{"has_more":false,"data":[`+model("claude-a", "active", no)+`,`+model("claude-b", "deprecated", yes)+`,`+model("claude-c", "retired", yes)+`]}`)
	// Another account in the environment must not be used.
	t.Setenv("ANTHROPIC_API_KEY", "other")
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "other")
	t.Setenv("ANTHROPIC_BASE_URL", "http://127.0.0.1:1")

	models, err := LoadHostedModels(context.Background(), "Anthropic", "good")
	if err != nil || len(models) != 2 {
		t.Fatalf("models = %+v, %v; want the two that are not retired", models, err)
	}

	a, b := models[0], models[1]
	if a.ContextLength != 1_000_000 || a.MaxOutput != 128_000 || !a.Reasoning {
		t.Errorf("claude-a = %+v", a)
	}
	common := []harnessSession.Effort{"low", "medium", "high", "max"}
	if !slices.Equal(a.Effort.Levels, common) || !slices.Equal(b.Effort.Levels, append([]harnessSession.Effort{"off"}, common...)) {
		t.Errorf("levels = %v and %v", a.Effort.Levels, b.Effort.Levels)
	}
	if _, err := LoadHostedModels(context.Background(), "Anthropic", "bad"); err == nil || !strings.Contains(err.Error(), "invalid Anthropic API key") {
		t.Fatalf("bad key: %v", err)
	}
}
