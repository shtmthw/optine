package harnessCore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/mattthew/optine/internal/harnessPermissions"
	"github.com/mattthew/optine/internal/harnessSession"
	"github.com/mattthew/optine/internal/harnessTools"
)

// fitSession is a mid-run session with turns old turns of oldChars bytes,
// measured at 4 bytes a token.
func fitSession(t *testing.T, window, turns, oldChars int) *harnessSession.Session {
	t.Helper()

	sess := limitTestSession(t)
	sess.TotalUserMessages = 0
	sess.SystemPrompt = "sys"
	sess.ContextLimit = window
	for n := 1; n <= turns; n++ {
		sess.AppendUser(fmt.Sprint("question-", n))
		sess.Messages = append(sess.Messages, harnessSession.Message{Role: "assistant", Content: strings.Repeat("a", oldChars)})
	}
	sess.AppendUser("current question")
	measureAt4(sess)

	return sess
}

// measureAt4 measures the history at exactly 4 bytes a token.
func measureAt4(sess *harnessSession.Session) {
	sess.LastPromptTokens = 0
	sess.RecordPromptTokens(sess.EstimatePromptTokens())
}

// compactOneTurn compacts one more turn per call, the least progress possible.
func compactOneTurn(sess *harnessSession.Session, calls *int) CompactFunc {
	return func() bool {
		*calls++
		latest, _ := sess.LatestCompaction()
		if latest.ThroughTurn >= sess.TotalUserMessages-1 {
			return false
		}
		sess.AddCompaction(fmt.Sprint("SUMMARY-", latest.ThroughTurn+1), latest.ThroughTurn+1)
		sess.RescalePromptTokens()
		return true
	}
}

// addToolBlock appends one tool call and its result of resultChars.
func addToolBlock(sess *harnessSession.Session, n, resultChars int) {
	id := fmt.Sprint("call_", n)
	sess.Messages = append(sess.Messages,
		harnessSession.Message{Role: "assistant", ToolCalls: []harnessSession.ToolCall{{ID: id, Name: "bash", Arguments: map[string]any{"command": fmt.Sprint("step ", n)}}}},
		harnessSession.Message{Role: "tool", ToolCallID: id, Content: fmt.Sprintf("result-%d %s", n, strings.Repeat("r", resultChars))},
	)
}

func setNoConfigDir(t *testing.T) {
	t.Helper()

	old := harnessPermissions.AuthPath
	harnessPermissions.AuthPath = ""
	t.Cleanup(func() { harnessPermissions.AuthPath = old })
}

// One request can need several compactions.
func TestFitCompactsAsOftenAsNeeded(t *testing.T) {
	// About 7,000 tokens, 700 per turn: two compactions get under 6,144.
	sess := fitSession(t, 8192, 10, 2800)
	if full, _ := sess.NearlyFull(); !full {
		t.Fatalf("setup: estimate %d is not nearly full", sess.EstimatePromptTokens())
	}

	calls := 0
	if err := newContextFitter(sess, compactOneTurn(sess, &calls)).beforeRequest(); err != nil {
		t.Fatal(err)
	}

	if len(sess.Compactions) < 2 || calls != len(sess.Compactions) {
		t.Fatalf("compactions = %d in %d calls, want several, each one a success", len(sess.Compactions), calls)
	}
	if full, _ := sess.NearlyFull(); full {
		t.Fatalf("still nearly full after compacting: estimate %d", sess.EstimatePromptTokens())
	}

	// One fewer compaction would not have been enough.
	before := sess.Compactions[len(sess.Compactions)-1]
	sess.Compactions = sess.Compactions[:len(sess.Compactions)-1]
	sess.RescalePromptTokens()
	if full, _ := sess.NearlyFull(); !full {
		t.Fatalf("compaction #%d was not needed", before.Number)
	}
}

// Compaction is retried on later requests until it is first refused.
func TestFitKeepsCompactingAcrossRequestsUntilRefused(t *testing.T) {
	// Two of the four turns must go before the first request fits.
	sess := fitSession(t, 8192, 4, 9000)

	calls := 0
	fit := newContextFitter(sess, compactOneTurn(sess, &calls))
	if err := fit.beforeRequest(); err != nil {
		t.Fatal(err)
	}
	if calls != 2 || len(sess.Compactions) != 2 {
		t.Fatalf("first request: %d calls, %d compactions; want 2 of 2", calls, len(sess.Compactions))
	}

	// Filled again: the last two turns go, then compaction is refused.
	addToolBlock(sess, 1, 30_000)
	_ = fit.beforeRequest()
	if len(sess.Compactions) != 4 || calls != 5 || !fit.compactDone {
		t.Fatalf("second request: %d compactions in %d calls, done=%v; want 4 in 5, refused", len(sess.Compactions), calls, fit.compactDone)
	}

	// After the refusal, no request of the run tries again.
	addToolBlock(sess, 2, 30_000)
	_ = fit.beforeRequest()
	if calls != 5 {
		t.Fatalf("calls = %d after the refusal, want no more than 5", calls)
	}
}

// Once compaction is refused, older results are cleared oldest first, each
// naming the file that holds it; an already saved result reuses its file.
func TestFitClearsOlderToolResultsOldestFirst(t *testing.T) {
	sess := fitSession(t, 8192, 0, 0)

	addToolBlock(sess, 1, 7000)
	// Result 2 was cut down when it came in; its full output is saved.
	addToolBlock(sess, 2, 0)
	saved, err := saveToolOutput(sess, "bash", "the full output of step 2")
	if err != nil {
		t.Fatal(err)
	}
	sess.Messages[len(sess.Messages)-1].Content = "result-2 start\n[... The full output is saved at " + saved + ": read it with read_file ...]\n" + strings.Repeat("p", 5000)
	addToolBlock(sess, 3, 7000)
	addToolBlock(sess, 4, 7000)
	addToolBlock(sess, 5, 7000) // the latest response
	// About 8,300 tokens; clearing results 1 and 2 gets under 6,144.
	measureAt4(sess)

	originals := map[int]string{}
	for i, msg := range sess.Messages {
		if msg.Role == "tool" {
			originals[i] = msg.Content
		}
	}

	if err := newContextFitter(sess, func() bool { return false }).beforeRequest(); err != nil {
		t.Fatal(err)
	}
	if full, _ := sess.NearlyFull(); full {
		t.Fatalf("still nearly full: estimate %d", sess.EstimatePromptTokens())
	}

	var cleared []int
	for i, msg := range sess.Messages {
		if msg.Role != "tool" || msg.Content == originals[i] {
			continue
		}
		cleared = append(cleared, i)

		m := regexpSavedIn(msg.Content)
		if !strings.HasPrefix(msg.Content, "[output of bash cleared to save context; the full output is saved at ") || m == "" {
			t.Fatalf("cleared result %d: %q", i, msg.Content)
		}
		data, err := os.ReadFile(m)
		if err != nil {
			t.Fatal(err)
		}
		want := originals[i]
		if strings.Contains(originals[i], "The full output is saved at "+saved) {
			want = "the full output of step 2"
			if m != saved {
				t.Fatalf("result 2 was saved again at %s instead of reusing %s", m, saved)
			}
		}
		if string(data) != want {
			t.Fatalf("cleared result %d's file holds %d bytes, want its %d", i, len(data), len(want))
		}
	}

	// Results sit at 2, 4, 6, ... after the user message at 0.
	if !slices.Equal(cleared, []int{2, 4}) {
		t.Fatalf("cleared results at %v, want [2 4], the oldest first", cleared)
	}
	if last := len(sess.Messages) - 1; sess.Messages[last].Content != originals[last] {
		t.Fatal("the latest response's result was cleared")
	}
}

// regexpSavedIn is the file a cleared note names.
func regexpSavedIn(note string) string {
	_, rest, ok := strings.Cut(note, "the full output is saved at ")
	if !ok {
		return ""
	}
	path, _, ok := strings.Cut(rest, ": read it with")
	if !ok {
		return ""
	}
	return path
}

func TestFitNeverClearsWhatItCannotSave(t *testing.T) {
	sess := fitSession(t, 8192, 0, 0)
	addToolBlock(sess, 1, 20_000)
	addToolBlock(sess, 2, 20_000)
	measureAt4(sess)
	before := sess.Messages[len(sess.Messages)-3].Content

	setNoConfigDir(t)

	fit := newContextFitter(sess, nil)
	fit.sent = 1 // a later request of the run
	if err := fit.beforeRequest(); !errors.Is(err, ErrContextFull) {
		t.Fatalf("err = %v, want ErrContextFull", err)
	}
	if sess.Messages[len(sess.Messages)-3].Content != before {
		t.Fatal("a result was cleared although it could not be saved")
	}
}

func TestFitClearsOnlyTheCurrentRun(t *testing.T) {
	sess := fitSession(t, 8192, 0, 0)
	addToolBlock(sess, 1, 6000) // the run of "current question"
	sess.Messages = append(sess.Messages, harnessSession.Message{Role: "assistant", Content: "done"})
	sess.AppendUser("next question")
	addToolBlock(sess, 2, 100)
	sess.RecordPromptTokens(sess.ContextLimit)

	// Messages: the earlier run's user message, call and result at 0-2.
	earlier := sess.Messages[2].Content
	if clearOldestToolResult(sess) {
		t.Fatal("cleared something although the current run has nothing but its latest response")
	}
	if sess.Messages[2].Content != earlier {
		t.Fatal("an earlier run's result was cleared")
	}
}

// The estimate never stops a run's first request, only later ones.
func TestFitRefusesOnlyALaterRequestThatCannotFit(t *testing.T) {
	sess := fitSession(t, 8192, 0, 0)
	addToolBlock(sess, 1, 40_000) // the latest response: never cleared
	measureAt4(sess)

	fit := newContextFitter(sess, func() bool { return false })
	if err := fit.beforeRequest(); err != nil {
		t.Fatalf("first request: %v", err)
	}
	if err := fit.beforeRequest(); !errors.Is(err, ErrContextFull) {
		t.Fatalf("second request: err = %v, want ErrContextFull", err)
	}
}

func TestIsContextLengthError(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		detail string
		want   bool
	}{
		{"vLLM", 400, `{"object":"error","message":"This model's maximum context length is 8192 tokens. However, you requested 9000 tokens (8000 in the messages, 1000 in the completion).","type":"BadRequestError","code":400}`, true},
		{"OpenRouter", 400, "This endpoint's maximum context length is 8192 tokens. However, you requested about 9000 tokens.", true},
		{"OpenAI code", 400, `{"error":{"message":"too long","code":"context_length_exceeded"}}`, true},
		{"Ollama refusing", 400, `{"error":"the input length exceeds the context length"}`, true},
		{"Ollama 500", 500, `{"error":"input exceeds the context window"}`, true},
		{"too long by its own words", 413, "prompt is too long", true},
		{"an unrelated bad request", 400, `{"error":"model 'x' not found"}`, false},
		{"an auth error", 401, "invalid api key", false},
		{"success", 200, "maximum context length", false},
	} {
		if got := isContextLengthError(tc.status, tc.detail); got != tc.want {
			t.Fatalf("%s: isContextLengthError = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// statusServer answers request n with reply(n) and logs each request body.
func statusServer(t *testing.T, urlVar *string, reply func(call int) (int, string)) *requestLog {
	t.Helper()

	log := &requestLog{}
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		log.mu.Lock()
		log.bodies = append(log.bodies, string(raw))
		call := len(log.bodies)
		log.mu.Unlock()
		mu.Unlock()

		status, body := reply(call)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		fmt.Fprint(w, body)
	}))
	t.Cleanup(srv.Close)

	old := *urlVar
	*urlVar = srv.URL
	t.Cleanup(func() { *urlVar = old })

	return log
}

func TestProviderErrorMatchesContextLength(t *testing.T) {
	for name, body := range map[string]string{
		"vLLM":       `{"object":"error","message":"This model's maximum context length is 8192 tokens. However, you requested 9000 tokens.","type":"BadRequestError","code":400}`,
		"OpenRouter": `{"error":{"message":"This endpoint's maximum context length is 8192 tokens. However, you requested about 9000 tokens.","code":400}}`,
		"Ollama":     `{"error":"the input length exceeds the context length"}`,
	} {
		statusServer(t, &vLLMChatURL, func(int) (int, string) { return 400, body })
		err := postJSON(context.Background(), vLLMChatURL, map[string]string{}, &struct{}{})
		if !errors.Is(err, ErrContextLength) {
			t.Fatalf("%s: err = %v, want ErrContextLength", name, err)
		}
	}

	statusServer(t, &vLLMChatURL, func(int) (int, string) { return 400, `{"error":"model 'x' not found"}` })
	if err := postJSON(context.Background(), vLLMChatURL, map[string]string{}, &struct{}{}); err == nil || errors.Is(err, ErrContextLength) {
		t.Fatalf("an unrelated 400: err = %v", err)
	}
}

// readFileCall asks for read_file on nativeTools.go in the given loop's shape;
// the working directory needs no approval.
func readFileCall(kind harnessSession.Kind, id, start, end int) string {
	args := fmt.Sprintf(`{"path":"nativeTools.go","start_line":%d,"end_line":%d}`, start, end)

	switch kind {
	case harnessSession.OllamaNative:
		return fmt.Sprintf(`{"message":{"role":"assistant","content":"","tool_calls":[{"id":"call_%d","function":{"name":"read_file","arguments":%s}}]},"prompt_eval_count":1}`, id, args)
	case harnessSession.OpenAICompatNative:
		return fmt.Sprintf(`{"choices":[{"index":0,"message":{"role":"assistant","content":"","tool_calls":[{"id":"call_%d","type":"function","function":{"name":"read_file","arguments":%q}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":1}}`, id, args)
	default:
		return ollamaEnvelopeBody(fmt.Sprintf(`{"type":"tool_call","tool":"read_file","arguments":%s}`, args))
	}
}

// contextLengthBody is the loop's provider rejecting a request as too long.
func contextLengthBody(kind harnessSession.Kind) string {
	if kind == harnessSession.OpenAICompatNative {
		return `{"object":"error","message":"This model's maximum context length is 2048 tokens. However, you requested 2300 tokens.","type":"BadRequestError","code":400}`
	}
	return `{"error":"the input length exceeds the context length"}`
}

func loopSession(t *testing.T, kind harnessSession.Kind, window int) *harnessSession.Session {
	t.Helper()

	sess := twoTurnSession(t, kind)
	sess.SystemPrompt = "sys"
	sess.ContextLimit = window

	return sess
}

// toolResults returns the contents of the tool results in the history.
func toolResults(sess *harnessSession.Session) []string {
	var out []string
	for _, msg := range sess.Messages {
		if isToolResult(msg) {
			out = append(out, msg.Content)
		}
	}
	return out
}

// A run that keeps reading files on a small window compacts, then clears
// older results, and finishes with every request under the window.
func TestLongRunClearsOlderToolResultsInEveryLoop(t *testing.T) {
	const window, reads, span = 2048, 6, 30

	for _, loop := range midRunLoops {
		t.Run(loop.name, func(t *testing.T) {
			var log *requestLog
			log = recordingServer(t, loop.urlVar, func(call int) string {
				measured := promptCharsOf(t, log.all()[call-1]) / 4
				if call <= reads {
					return withPromptTokens(readFileCall(loop.kind, call, (call-1)*span+1, call*span), measured)
				}
				return withPromptTokens(loop.final(), measured)
			})

			sess := loopSession(t, loop.kind, window)
			attempts := 0
			out, err := loop.run(sess, func() bool { attempts++; return compactTurnOne(sess) })
			if err != nil || out != "done" {
				t.Fatalf("run: out=%q err=%v", out, err)
			}

			results := toolResults(sess)
			if len(results) != reads {
				t.Fatalf("tool results = %d, want %d", len(results), reads)
			}
			cleared := 0
			for i, r := range results {
				if !strings.HasPrefix(r, "[output of read_file cleared") {
					continue
				}
				cleared++
				data, err := os.ReadFile(regexpSavedIn(r))
				if err != nil {
					t.Fatalf("result %d: %v", i+1, err)
				}
				first, _ := harnessTools.ReadFile("nativeTools.go", i*span+1, i*span+1)
				if firstLine, _, _ := strings.Cut(first, "\n"); !strings.HasPrefix(string(data), firstLine+"\n") {
					t.Fatalf("result %d's saved file does not hold lines %d-%d", i+1, i*span+1, (i+1)*span)
				}
			}
			if cleared == 0 {
				t.Fatal("no result was cleared")
			}
			if strings.HasPrefix(results[len(results)-1], "[output of") {
				t.Fatal("the latest result was cleared")
			}
			if !sess.IsCompacted() || attempts < 1 {
				t.Fatalf("compaction was not tried first: attempts=%d", attempts)
			}

			for i, body := range log.all() {
				if tokens := promptCharsOf(t, body) / 4; tokens >= window {
					t.Fatalf("request %d carried about %d tokens, the window is %d", i+1, tokens, window)
				}
			}
		})
	}
}

func TestContextLengthRejectionIsRetriedShrunkInEveryLoop(t *testing.T) {
	const span = 30

	for _, loop := range midRunLoops {
		t.Run(loop.name, func(t *testing.T) {
			log := statusServer(t, loop.urlVar, func(call int) (int, string) {
				switch {
				case call <= 3:
					return 200, readFileCall(loop.kind, call, (call-1)*span+1, call*span)
				case call == 4:
					return 400, contextLengthBody(loop.kind)
				}
				return 200, loop.final()
			})

			// Too big a window to fill, so only the rejection shrinks it.
			sess := loopSession(t, loop.kind, 131_072)
			out, err := loop.run(sess, func() bool { return false })
			if err != nil || out != "done" {
				t.Fatalf("run: out=%q err=%v", out, err)
			}

			requests := log.all()
			if len(requests) != 5 {
				t.Fatalf("requests = %d, want 5 (the rejected one sent again)", len(requests))
			}
			if !strings.Contains(requests[4], "[output of read_file cleared") || strings.Contains(requests[3], "[output of read_file cleared") {
				t.Fatal("the request was not sent again shrunk")
			}
		})
	}
}

func TestContextLengthRejectionWithNothingToShrink(t *testing.T) {
	for _, loop := range midRunLoops {
		t.Run(loop.name, func(t *testing.T) {
			log := statusServer(t, loop.urlVar, func(int) (int, string) { return 400, contextLengthBody(loop.kind) })

			_, err := loop.run(loopSession(t, loop.kind, 8192), func() bool { return false })
			if !errors.Is(err, ErrContextFull) || !errors.Is(err, ErrContextLength) {
				t.Fatalf("err = %v, want ErrContextFull wrapping ErrContextLength", err)
			}
			if n := len(log.all()); n != 1 {
				t.Fatalf("requests = %d, want 1", n)
			}
		})
	}
}

func TestContextLengthRetriesAreBounded(t *testing.T) {
	const reads, span = 12, 20

	for _, loop := range midRunLoops {
		t.Run(loop.name, func(t *testing.T) {
			log := statusServer(t, loop.urlVar, func(call int) (int, string) {
				if call <= reads {
					return 200, readFileCall(loop.kind, call, (call-1)*span+1, call*span)
				}
				return 400, contextLengthBody(loop.kind)
			})

			_, err := loop.run(loopSession(t, loop.kind, 131_072), nil)
			if !errors.Is(err, ErrContextFull) {
				t.Fatalf("err = %v, want ErrContextFull", err)
			}
			if n, want := len(log.all()), reads+maxContextRetries+1; n != want {
				t.Fatalf("requests = %d, want %d", n, want)
			}
		})
	}
}

func TestAgentLoopCutsAMessageTooLargeForTheWindow(t *testing.T) {
	sess := interruptEnv(t)
	log := recordingServer(t, &ollamaChatURL, func(int) string { return ollamaNativeFinalAnswer() })

	full := "please look at this log\n" + numberedLines("pasted", 800, 40) + "what is wrong?\n"
	if out, err := runAgentLoop(context.Background(), sess, full); err != nil || out != "done" {
		t.Fatalf("run: out=%q err=%v", out, err)
	}

	stored := sess.Messages[len(sess.Messages)-2]
	if !harnessSession.IsUserTurn(stored) || len(stored.Content) > toolResultsBudget(sess.ContextLimit) {
		t.Fatalf("stored message is %d bytes (user turn: %v)", len(stored.Content), harnessSession.IsUserTurn(stored))
	}
	if !strings.HasPrefix(stored.Content, "please look at this log\n") || !strings.HasSuffix(stored.Content, "what is wrong?\n") {
		t.Fatal("the cut message lost its start or end")
	}
	if got := FullUserMessage(stored.Content); got != full {
		t.Fatalf("FullUserMessage gave %d bytes, want the full %d", len(got), len(full))
	}

	// Named after message 1: a rewind to 2 keeps it, a rewind to 1 removes it.
	m := fullMessageRe.FindStringSubmatch(stored.Content)
	if m == nil || !strings.HasPrefix(filepath.Base(m[1]), "m1-message-") {
		t.Fatalf("message saved as %v, want m1-message-*", m)
	}
	if err := ForgetSavedToolOutputFrom(sess.UID, 2); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(m[1]); err != nil {
		t.Fatal("a rewind to a later message removed the message's file")
	}
	if err := ForgetSavedToolOutputFrom(sess.UID, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(m[1]); !os.IsNotExist(err) {
		t.Fatal("a rewind to the message kept its file")
	}

	var req struct {
		Messages []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal([]byte(log.all()[0]), &req); err != nil {
		t.Fatal(err)
	}
	for _, msg := range req.Messages {
		if msg.Role == "user" && (msg.Content == full || len(msg.Content) > toolResultsBudget(sess.ContextLimit)) {
			t.Fatalf("the request carried a %d-byte user message", len(msg.Content))
		}
	}

	short := "a short question"
	if got := limitUserMessage(sess, short); got != short || FullUserMessage(short) != short {
		t.Fatal("a message that fits was changed")
	}
}

func TestLimitUserMessageSendsWholeWhenItCannotSave(t *testing.T) {
	sess := limitTestSession(t)
	setNoConfigDir(t)

	full := numberedLines("pasted", 800, 40)
	if got := limitUserMessage(sess, full); got != full {
		t.Fatalf("message was cut to %d bytes although it could not be saved", len(got))
	}
}
