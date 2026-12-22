package harnessCore

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/shtmthw/optine/internal/harnessPermissions"
	"github.com/shtmthw/optine/internal/harnessSession"
	"github.com/shtmthw/optine/internal/provider"
)

// hostedServer stands in for one hosted provider: it serves the model list
// and answers message requests from replies, checking each request against the
// API's own rules before it does.
type hostedServer struct {
	bodies []map[string]any
	header http.Header
}

func (s *hostedServer) last() map[string]any { return s.bodies[len(s.bodies)-1] }

func newHostedServer(t *testing.T, providerName, models string, check func(map[string]any) string, replies ...string) *hostedServer {
	t.Helper()

	s := &hostedServer{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer secret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/models") {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, models)
			return
		}

		data, _ := io.ReadAll(r.Body)
		var body map[string]any
		if err := json.Unmarshal(data, &body); err != nil {
			t.Errorf("request is not JSON: %v", err)
		}
		if problem := check(body); problem != "" {
			t.Errorf("request %d breaks the API's rules: %s\n%s", len(s.bodies)+1, problem, data)
		}
		s.bodies, s.header = append(s.bodies, body), r.Header

		if len(s.bodies) > len(replies) {
			t.Errorf("unexpected request %d", len(s.bodies))
			w.WriteHeader(http.StatusTeapot)
			return
		}
		reply := replies[len(s.bodies)-1]
		if status, text, ok := strings.Cut(reply, "|"); ok && len(status) == 3 {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("X-Should-Retry", "false")
			code := 0
			fmt.Sscan(status, &code)
			w.WriteHeader(code)
			fmt.Fprint(w, text)
			return
		}
		if providerName == "Anthropic" {
			w.Header().Set("Content-Type", "text/event-stream")
		}
		fmt.Fprint(w, reply)
	}))
	t.Cleanup(srv.Close)

	oldOpenAI, oldAnthropic := provider.OpenAIBaseURL, provider.AnthropicBaseURL
	provider.OpenAIBaseURL, provider.AnthropicBaseURL = srv.URL, srv.URL
	auth := `{"connections":{"openai":{"api_key":"secret"},"anthropic":{"api_key":"secret"}}}`
	if err := os.WriteFile(harnessPermissions.AuthPath, []byte(auth), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		provider.OpenAIBaseURL, provider.AnthropicBaseURL = oldOpenAI, oldAnthropic
		os.Remove(harnessPermissions.AuthPath)
	})
	if _, err := provider.LoadHostedModels(context.Background(), providerName, "secret"); err != nil {
		t.Fatal(err)
	}

	return s
}

func hostedSession(t *testing.T, providerName, model string) *harnessSession.Session {
	t.Helper()

	sess := testSession(t, harnessSession.KindFor(providerName, true))
	sess.Provider, sess.Model, sess.ContextLimit = providerName, model, 200_000
	support, err := provider.EffortSupportFor(context.Background(), providerName, model)
	if err != nil {
		t.Fatal(err)
	}
	sess.EffortSupport = support
	sess.BeginRun()

	return sess
}

func runHosted(sess *harnessSession.Session, message string) (string, error) {
	sess.AppendUser(message)
	return NativeToolAgentCall(context.Background(), sess, bufio.NewReader(strings.NewReader("")), sess.Provider, sess.Model, nil)
}

// foreignHistory is a conversation another provider had, with the call IDs
// that make trouble: missing, repeated, and with characters Anthropic refuses.
func foreignHistory(sess *harnessSession.Session) {
	call := func(id string) harnessSession.ToolCall {
		return harnessSession.ToolCall{ID: id, Name: "bash", Arguments: map[string]any{"command": "ls"}}
	}
	sess.AppendUser("earlier")
	sess.Messages = append(sess.Messages,
		harnessSession.Message{Role: "assistant", Content: "looking", ToolCalls: []harnessSession.ToolCall{call(""), call("")}},
		harnessSession.Message{Role: "tool", Content: "first"},
		harnessSession.Message{Role: "tool", Content: ""},
		harnessSession.Message{Role: "assistant", ToolCalls: []harnessSession.ToolCall{call("functions.bash:0")}},
		harnessSession.Message{Role: "tool", ToolCallID: "functions.bash:0", Content: "third"},
		harnessSession.Message{Role: "assistant", ToolCalls: []harnessSession.ToolCall{call("functions.bash:0")}},
		harnessSession.Message{Role: "tool", ToolCallID: "functions.bash:0", Content: "fourth"},
	)
	sess.AppendInterrupted()
}

func asMap(v any) map[string]any { m, _ := v.(map[string]any); return m }
func asList(v any) []any         { l, _ := v.([]any); return l }

func sameJSON(t *testing.T, got, want any) bool {
	t.Helper()
	a, _ := json.Marshal(got)
	b, _ := json.Marshal(want)
	return string(a) == string(b)
}

// saveAndLoad sends the session through its file, as /resume does.
func saveAndLoad(t *testing.T, sess *harnessSession.Session) *harnessSession.Session {
	t.Helper()
	if err := harnessSession.Commit(sess); err != nil {
		t.Fatal(err)
	}
	loaded, err := harnessSession.Load(sess.UID)
	if err != nil {
		t.Fatal(err)
	}
	loaded.EffortSupport = sess.EffortSupport
	return loaded
}

// ---- Anthropic ----

func supported(b bool) string { return fmt.Sprintf(`{"supported":%t}`, b) }

func anthropicModelJSON(id string, adaptive, disabled, effort bool) string {
	return fmt.Sprintf(`{"type":"model","id":%q,"display_name":"x","created_at":"2026-01-01T00:00:00Z","lifecycle":"active","max_input_tokens":1000000,"max_tokens":128000,
		"capabilities":{"effort":{"supported":%t,"low":%s,"medium":%s,"high":%s,"xhigh":%s,"max":%s},
		"thinking":{"supported":true,"types":{"adaptive":%s,"disabled":%s,"enabled":%s,"between_tools":%s}}}}`,
		id, effort, supported(effort), supported(effort), supported(effort), supported(false), supported(effort),
		supported(adaptive), supported(disabled), supported(!adaptive), supported(false))
}

var anthropicList = `{"data":[` + strings.Join([]string{
	anthropicModelJSON("claude-always", true, false, true),
	anthropicModelJSON("claude-switch", true, true, true),
	anthropicModelJSON("claude-plain", false, true, false),
}, ",") + `],"has_more":false,"first_id":"a","last_id":"b"}`

// checkAnthropic applies the Messages API's rules on message order and blocks.
func checkAnthropic(body map[string]any) string {
	if body["max_tokens"] == nil || body["stream"] != true {
		return "max_tokens and stream are needed"
	}

	seen := map[string]bool{}
	var open []string
	role := "assistant"
	for i, m := range asList(body["messages"]) {
		msg := asMap(m)
		if msg["role"] == role {
			return fmt.Sprintf("message %d repeats role %s", i, role)
		}
		role, _ = msg["role"].(string)

		var results []string
		for j, b := range asList(msg["content"]) {
			block := asMap(b)
			switch block["type"] {
			case "text":
				if strings.TrimSpace(fmt.Sprint(block["text"])) == "" {
					return fmt.Sprintf("message %d has an empty text block", i)
				}
			case "tool_use":
				id := fmt.Sprint(block["id"])
				if seen[id] || strings.Trim(id, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_-") != "" || id == "" {
					return fmt.Sprintf("message %d has a repeated or invalid tool_use id %q", i, id)
				}
				if block["input"] == nil {
					return "tool_use needs input"
				}
				seen[id] = true
				open = append(open, id)
			case "tool_result":
				if j != len(results) {
					return fmt.Sprintf("message %d has a tool_result after other content", i)
				}
				for _, part := range asList(block["content"]) {
					if asMap(part)["text"] == "" {
						return "empty text in a tool_result"
					}
				}
				results = append(results, fmt.Sprint(block["tool_use_id"]))
			}
		}
		if role == "user" {
			if !slices.Equal(results, open) {
				return fmt.Sprintf("message %d answers %v, want %v", i, results, open)
			}
			open = nil
		}
	}
	if role != "user" {
		return "the last message is not from the user"
	}

	return ""
}

// anthropicStream is a streamed reply with the given blocks. A block is its
// start event's content_block and the deltas that fill it.
func anthropicStream(stop string, blocks ...[]string) string {
	var b strings.Builder
	event := func(kind, data string) { fmt.Fprintf(&b, "event: %s\ndata: %s\n\n", kind, data) }

	event("message_start", `{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"m","content":[],"stop_reason":null,"usage":{"input_tokens":10,"cache_creation_input_tokens":200,"cache_read_input_tokens":3000,"output_tokens":1}}}`)
	for i, block := range blocks {
		event("content_block_start", fmt.Sprintf(`{"type":"content_block_start","index":%d,"content_block":%s}`, i, block[0]))
		for _, delta := range block[1:] {
			event("content_block_delta", fmt.Sprintf(`{"type":"content_block_delta","index":%d,"delta":%s}`, i, delta))
		}
		event("content_block_stop", fmt.Sprintf(`{"type":"content_block_stop","index":%d}`, i))
	}
	event("message_delta", fmt.Sprintf(`{"type":"message_delta","delta":{"stop_reason":%q,"stop_details":{"type":"refusal","category":"cyber","explanation":"because"}},"usage":{"output_tokens":9}}`, stop))
	event("message_stop", `{"type":"message_stop"}`)

	return b.String()
}

func textBlock(text string) []string {
	return []string{`{"type":"text","text":""}`, fmt.Sprintf(`{"type":"text_delta","text":%q}`, text)}
}

var thinkingBlock = []string{`{"type":"thinking","thinking":"","signature":""}`, `{"type":"signature_delta","signature":"SIGNED=="}`}

func toolBlock(id, input string) []string {
	return []string{
		fmt.Sprintf(`{"type":"tool_use","id":%q,"name":"not_a_real_tool","input":{}}`, id),
		fmt.Sprintf(`{"type":"input_json_delta","partial_json":%q}`, input[:len(input)/2]),
		fmt.Sprintf(`{"type":"input_json_delta","partial_json":%q}`, input[len(input)/2:]),
	}
}

func TestAnthropicToolRoundTrip(t *testing.T) {
	s := newHostedServer(t, "Anthropic", anthropicList, checkAnthropic,
		anthropicStream("tool_use", thinkingBlock, textBlock("let me look"), toolBlock("toolu_1", `{"path":"a"}`), toolBlock("toolu_2", `{"path":"b"}`)),
		anthropicStream("end_turn", textBlock("done")),
		anthropicStream("end_turn", textBlock("again")),
	)
	sess := hostedSession(t, "Anthropic", "claude-always")
	sess.Effort = harnessSession.EffortHigh
	foreignHistory(sess)

	out, err := runHosted(sess, "hi")
	if err != nil || out != "done" {
		t.Fatalf("answer = %q, %v", out, err)
	}
	if sess.LastPromptTokens != 3210 {
		t.Errorf("prompt tokens = %d, want cached ones counted too: 3210", sess.LastPromptTokens)
	}

	body := s.last()
	if got := asMap(body["thinking"]); got["type"] != "adaptive" || asMap(got["block_binding"])["prefix_mismatch_behavior"] != "drop_block" {
		t.Errorf("thinking = %v", got)
	}
	if !strings.Contains(strings.Join(s.header.Values("Anthropic-Beta"), ","), "thinking-binding-controls-2026-08-01") {
		t.Errorf("beta header = %v", s.header.Values("Anthropic-Beta"))
	}
	if asMap(body["output_config"])["effort"] != "high" || asMap(body["cache_control"])["type"] != "ephemeral" || body["max_tokens"] != 128000.0 {
		t.Errorf("effort, cache or max_tokens is wrong: %v %v %v", body["output_config"], body["cache_control"], body["max_tokens"])
	}
	if len(asList(body["tools"])) != len(nativeTools()) || asMap(asMap(asList(body["tools"])[0])["input_schema"])["type"] != "object" {
		t.Errorf("tools = %v", body["tools"])
	}

	// The reply goes back whole and in order, and its two results together.
	history := asList(body["messages"])
	reply := asList(asMap(history[len(history)-2])["content"])
	if len(reply) != 4 || asMap(reply[0])["signature"] != "SIGNED==" || asMap(asMap(reply[2])["input"])["path"] != "a" {
		t.Fatalf("the reply was sent back as %v", reply)
	}

	// The same after a save and a load, and nothing sent before has changed.
	sess = saveAndLoad(t, sess)
	if _, err := runHosted(sess, "more"); err != nil {
		t.Fatal(err)
	}
	for i, msg := range history {
		if !sameJSON(t, asList(s.last()["messages"])[i], msg) {
			t.Fatalf("message %d changed between requests:\n%v\n%v", i, msg, asList(s.last()["messages"])[i])
		}
	}
	if !sameJSON(t, s.last()["system"], body["system"]) || !sameJSON(t, s.last()["tools"], body["tools"]) {
		t.Fatal("the system prompt or tools changed between requests")
	}
}

// What each kind of model is asked for: thinking always on, turned off with
// /effort off (then no thinking may go back), and a model without it.
func TestAnthropicThinkingPerModel(t *testing.T) {
	for _, tc := range []struct {
		model    string
		effort   harnessSession.Effort
		thinking string
		sent     string
		replayed int
	}{
		{"claude-always", harnessSession.EffortDefault, "adaptive", "", 2},
		{"claude-always", harnessSession.EffortOff, "adaptive", "", 2}, // not accepted, so not sent
		{"claude-always", harnessSession.EffortXHigh, "adaptive", "", 2},
		{"claude-switch", harnessSession.EffortMax, "adaptive", "max", 2},
		{"claude-switch", harnessSession.EffortOff, "disabled", "", 1},
		{"claude-plain", harnessSession.EffortHigh, "", "", 1},
	} {
		t.Run(fmt.Sprint(tc.model, " ", tc.effort), func(t *testing.T) {
			s := newHostedServer(t, "Anthropic", anthropicList, checkAnthropic,
				anthropicStream("tool_use", thinkingBlock, toolBlock("toolu_1", `{}`)),
				anthropicStream("end_turn", textBlock("done")),
			)
			sess := hostedSession(t, "Anthropic", tc.model)
			sess.Effort = tc.effort
			if _, err := runHosted(sess, "hi"); err != nil {
				t.Fatal(err)
			}

			body := s.last()
			if got, _ := asMap(body["thinking"])["type"].(string); got != tc.thinking {
				t.Errorf("thinking = %q, want %q", got, tc.thinking)
			}
			if got, _ := asMap(body["output_config"])["effort"].(string); got != tc.sent {
				t.Errorf("effort = %q, want %q", got, tc.sent)
			}
			if got := len(asList(asMap(asList(body["messages"])[1])["content"])); got != tc.replayed {
				t.Errorf("the reply went back with %d blocks, want %d", got, tc.replayed)
			}
		})
	}
}

func TestAnthropicStops(t *testing.T) {
	tooLong := `400|{"type":"error","error":{"type":"invalid_request_error","message":"prompt is too long: 1000001 tokens > 1000000 maximum"}}`

	for _, tc := range []struct {
		name    string
		replies []string
		answer  string
		err     error
	}{
		{"refusal", []string{anthropicStream("refusal")}, "", ErrRefused},
		{"cut off in an answer", []string{anthropicStream("max_tokens", textBlock("half an ans"))}, "half an ans", nil},
		{"cut off while thinking", []string{anthropicStream("max_tokens", thinkingBlock)}, "", ErrOutputLimit},
		{"cut off in a tool call", []string{anthropicStream("max_tokens", toolBlock("toolu_1", `{"path":"a`)), anthropicStream("end_turn", textBlock("done"))}, "done", nil},
		{"window full", []string{anthropicStream("model_context_window_exceeded", thinkingBlock)}, "", ErrContextFull},
		{"too long", []string{tooLong}, "", ErrContextFull},
		{"rate limited", []string{`429|{"type":"error","error":{"type":"rate_limit_error","message":"slow down"}}`}, "", ErrRateLimited},
		{"bad key", []string{`401|{"type":"error","error":{"type":"authentication_error","message":"invalid x-api-key"}}`}, "", ErrRejectedKey},
		{"empty", []string{anthropicStream("end_turn")}, "", ErrEmptyFinalAnswer},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newHostedServer(t, "Anthropic", anthropicList, checkAnthropic, tc.replies...)
			sess := hostedSession(t, "Anthropic", "claude-always")

			out, err := runHosted(sess, "hi")
			if out != tc.answer || !errors.Is(err, tc.err) {
				t.Fatalf("got %q, %v; want %q, %v", out, err, tc.answer, tc.err)
			}
			if len(s.bodies) != len(tc.replies) {
				t.Fatalf("%d requests, want %d", len(s.bodies), len(tc.replies))
			}
			for _, msg := range sess.Messages {
				if len(msg.ToolCalls) > 0 {
					t.Fatal("a tool call that was cut off was kept")
				}
			}
		})
	}
}

// ---- OpenAI ----

const openAIList = `{"object":"list","data":[{"id":"gpt-5.6-sol","created":5},{"id":"gpt-4.1","created":1}]}`

// checkOpenAI applies the Responses API's rules on calls and stored state.
func checkOpenAI(body map[string]any) string {
	if body["store"] != false {
		return "store must be false"
	}
	for _, tool := range asList(body["tools"]) {
		if asMap(tool)["strict"] != false {
			return "strict must be sent as false"
		}
	}

	open := map[string]bool{}
	for i, it := range asList(body["input"]) {
		item := asMap(it)
		id, _ := item["call_id"].(string)
		switch item["type"] {
		case "function_call":
			if id == "" || open[id] {
				return fmt.Sprintf("item %d has a repeated or missing call_id %q", i, id)
			}
			open[id] = true
		case "function_call_output":
			if !open[id] {
				return fmt.Sprintf("item %d answers unknown call %q", i, id)
			}
			delete(open, id)
		}
	}
	if len(open) > 0 {
		return fmt.Sprintf("calls %v have no result", open)
	}

	return ""
}

func openAIReply(status, extra string, items ...string) string {
	return fmt.Sprintf(`{"status":%q,%s"output":[%s],"usage":{"input_tokens":77}}`, status, extra, strings.Join(items, ","))
}

const (
	reasoningItem = `{"type":"reasoning","id":"rs_1","summary":[],"encrypted_content":"SEALED"}`
	callItem      = `{"type":"function_call","id":"fc_1","call_id":"call_a","name":"not_a_real_tool","arguments":"{\"path\":\"a\"}","status":"completed"}`
)

func messageItem(phase, text string) string {
	return fmt.Sprintf(`{"type":"message","id":"msg_1","role":"assistant","status":"completed","phase":%q,"content":[{"type":"output_text","text":%q,"annotations":[]}]}`, phase, text)
}

func TestOpenAIToolRoundTrip(t *testing.T) {
	s := newHostedServer(t, "OpenAI", openAIList, checkOpenAI,
		openAIReply("completed", "", reasoningItem, messageItem("commentary", "let me look"), callItem),
		openAIReply("completed", "", messageItem("commentary", "nearly"), messageItem("final_answer", "done")),
		openAIReply("completed", "", messageItem("final_answer", "again")),
	)
	sess := hostedSession(t, "OpenAI", "gpt-5.6-sol")
	sess.Effort = harnessSession.EffortOff
	foreignHistory(sess)

	out, err := runHosted(sess, "hi")
	if err != nil || out != "done" {
		t.Fatalf("answer = %q, %v", out, err)
	}
	if sess.LastPromptTokens != 77 {
		t.Errorf("prompt tokens = %d", sess.LastPromptTokens)
	}

	body := s.last()
	if asMap(body["reasoning"])["effort"] != "none" || !sameJSON(t, body["include"], []string{"reasoning.encrypted_content"}) {
		t.Errorf("reasoning = %v, include = %v", body["reasoning"], body["include"])
	}
	if body["instructions"] == "" || len(asList(body["tools"])) != len(nativeTools()) {
		t.Error("the system prompt or the tools are missing")
	}

	input := asList(body["input"])
	var sealed any
	if err := json.Unmarshal([]byte(reasoningItem), &sealed); err != nil {
		t.Fatal(err)
	}
	if !sameJSON(t, input[len(input)-4], sealed) || asMap(input[len(input)-3])["phase"] != "commentary" || asMap(input[len(input)-1])["call_id"] != "call_a" {
		t.Fatalf("the reply was sent back as %v", input[len(input)-4:])
	}

	sess = saveAndLoad(t, sess)
	if _, err := runHosted(sess, "more"); err != nil {
		t.Fatal(err)
	}
	for i, item := range input {
		if !sameJSON(t, asList(s.last()["input"])[i], item) {
			t.Fatalf("item %d changed between requests", i)
		}
	}
}

func TestOpenAIStops(t *testing.T) {
	cut := `"incomplete_details":{"reason":"max_output_tokens"},`
	badCall := strings.Replace(callItem, `{\"path\":\"a\"}`, `{\"path\":`, 1)

	for _, tc := range []struct {
		name    string
		replies []string
		answer  string
		err     error
	}{
		{"refusal", []string{openAIReply("completed", "", `{"type":"message","content":[{"type":"refusal","refusal":"no"}]}`)}, "", ErrRefused},
		{"filtered", []string{openAIReply("incomplete", `"incomplete_details":{"reason":"content_filter"},`)}, "", ErrRefused},
		{"cut off in an answer", []string{openAIReply("incomplete", cut, messageItem("final_answer", "half"))}, "half", nil},
		{"cut off while thinking", []string{openAIReply("incomplete", cut, reasoningItem)}, "", ErrOutputLimit},
		{"cut off in a tool call", []string{openAIReply("incomplete", cut, badCall), openAIReply("completed", "", messageItem("final_answer", "done"))}, "done", nil},
		{"bad tool arguments", []string{openAIReply("completed", "", badCall), openAIReply("completed", "", messageItem("final_answer", "done"))}, "done", nil},
		{"failed", []string{openAIReply("failed", `"error":{"code":"rate_limit_exceeded","message":"slow down"},`)}, "", ErrRateLimited},
		{"too long", []string{`400|{"error":{"code":"context_length_exceeded","message":"Your input exceeds the context window of this model."}}`}, "", ErrContextFull},
		{"bad key", []string{`401|{"error":{"message":"Incorrect API key provided"}}`}, "", ErrRejectedKey},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newHostedServer(t, "OpenAI", openAIList, checkOpenAI, tc.replies...)
			sess := hostedSession(t, "OpenAI", "gpt-5.6-sol")

			out, err := runHosted(sess, "hi")
			if out != tc.answer || !errors.Is(err, tc.err) {
				t.Fatalf("got %q, %v; want %q, %v", out, err, tc.answer, tc.err)
			}
			if len(s.bodies) != len(tc.replies) {
				t.Fatalf("%d requests, want %d", len(s.bodies), len(tc.replies))
			}
		})
	}
}

// A model without reasoning is not asked for any.
func TestOpenAIWithoutReasoning(t *testing.T) {
	s := newHostedServer(t, "OpenAI", openAIList, checkOpenAI, openAIReply("completed", "", messageItem("", "done")))
	sess := hostedSession(t, "OpenAI", "gpt-4.1")
	sess.Effort = harnessSession.EffortHigh

	if _, err := runHosted(sess, "hi"); err != nil {
		t.Fatal(err)
	}
	if s.last()["reasoning"] != nil || s.last()["include"] != nil {
		t.Fatalf("reasoning = %v, include = %v", s.last()["reasoning"], s.last()["include"])
	}
}

// A conversation moves between the two: each rebuilds the other's replies
// from the neutral fields and never sends the other's sealed reasoning.
func TestHostedProviderSwitch(t *testing.T) {
	sess := hostedSessionAfterOpenAI(t)

	s := newHostedServer(t, "Anthropic", anthropicList, checkAnthropic, anthropicStream("end_turn", textBlock("hello")))
	sess.Provider, sess.Model = "Anthropic", "claude-always"
	if _, err := runHosted(sess, "now you"); err != nil {
		t.Fatal(err)
	}
	if sent, _ := json.Marshal(s.last()); strings.Contains(string(sent), "SEALED") || !strings.Contains(string(sent), "let me look") {
		t.Fatalf("sent %s", sent)
	}

	o := newHostedServer(t, "OpenAI", openAIList, checkOpenAI, openAIReply("completed", "", messageItem("final_answer", "back")))
	sess.Provider, sess.Model = "OpenAI", "gpt-5.6-sol"
	if _, err := runHosted(sess, "and back"); err != nil {
		t.Fatal(err)
	}
	if sent, _ := json.Marshal(o.last()); !strings.Contains(string(sent), "SEALED") || !strings.Contains(string(sent), "hello") {
		t.Fatalf("sent %s", sent)
	}
}

func hostedSessionAfterOpenAI(t *testing.T) *harnessSession.Session {
	newHostedServer(t, "OpenAI", openAIList, checkOpenAI,
		openAIReply("completed", "", reasoningItem, messageItem("commentary", "let me look"), callItem),
		openAIReply("completed", "", messageItem("final_answer", "done")),
	)
	sess := hostedSession(t, "OpenAI", "gpt-5.6-sol")
	if _, err := runHosted(sess, "hi"); err != nil {
		t.Fatal(err)
	}

	return sess
}

func TestSummarizeHosted(t *testing.T) {
	s := newHostedServer(t, "Anthropic", anthropicList, checkAnthropic, anthropicStream("end_turn", textBlock("short")), anthropicStream("max_tokens", textBlock("sho")))
	if out, err := Summarize(context.Background(), "Anthropic", "claude-always", "sys", "text"); err != nil || out != "short" {
		t.Fatalf("got %q, %v", out, err)
	}
	if s.last()["tools"] != nil {
		t.Fatal("a summary request has tools")
	}
	if _, err := Summarize(context.Background(), "Anthropic", "claude-always", "sys", "text"); !errors.Is(err, ErrSummaryCutOff) {
		t.Fatalf("cut off summary: %v", err)
	}

	newHostedServer(t, "OpenAI", openAIList, checkOpenAI, openAIReply("completed", "", messageItem("final_answer", "short")))
	if out, err := Summarize(context.Background(), "OpenAI", "gpt-4.1", "sys", "text"); err != nil || out != "short" {
		t.Fatalf("got %q, %v", out, err)
	}
}
