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
	"strings"
	"sync"
	"testing"

	"github.com/mattthew/optine/internal/dataTypes"
	"github.com/mattthew/optine/internal/harnessSession"
)

const (
	compactedMarker = "SUMMARY-OF-TURN-ONE"
	firstTurnAnswer = "first turn answer"

	// overLimit is a prompt size past the auto-compaction threshold of a
	// session with the default context limit.
	overLimit = harnessSession.DefaultContextLimit
)

// withPromptTokens rewrites the prompt size a scripted provider body reports.
func withPromptTokens(body string, n int) string {
	body = strings.Replace(body, `"prompt_eval_count":1`, fmt.Sprintf(`"prompt_eval_count":%d`, n), 1)

	return strings.Replace(body, `"prompt_tokens":1`, fmt.Sprintf(`"prompt_tokens":%d`, n), 1)
}

// requestLog keeps every request body a scripted provider received, so a test
// can see which history each request was built from.
type requestLog struct {
	mu     sync.Mutex
	bodies []string
}

func (l *requestLog) all() []string {
	l.mu.Lock()
	defer l.mu.Unlock()

	return append([]string(nil), l.bodies...)
}

// requestRoles returns the roles of a logged request's messages, in order,
// and the system message's content. Ollama and the OpenAI shape both send a
// "messages" array of role/content objects.
func requestRoles(t *testing.T, body string) ([]string, string) {
	t.Helper()

	var req struct {
		Messages []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal([]byte(body), &req); err != nil {
		t.Fatalf("decode request: %v\n%s", err, body)
	}

	var roles []string
	system := ""
	for _, msg := range req.Messages {
		roles = append(roles, msg.Role)
		if msg.Role == "system" {
			system = msg.Content
		}
	}

	return roles, system
}

// recordingServer answers request n (1-based) with body(n) and logs the
// request. It points one endpoint var at the server and restores it after.
func recordingServer(t *testing.T, urlVar *string, body func(call int) string) *requestLog {
	t.Helper()

	log := &requestLog{}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)

		log.mu.Lock()
		log.bodies = append(log.bodies, string(raw))
		call := len(log.bodies)
		log.mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, body(call))
	}))
	t.Cleanup(srv.Close)

	old := *urlVar
	*urlVar = srv.URL
	t.Cleanup(func() { *urlVar = old })

	return log
}

// midRunLoops is every loop that can compact in the middle of a run.
var midRunLoops = []struct {
	name     string
	kind     harnessSession.Kind
	urlVar   *string
	toolCall func() string
	final    func() string
	run      func(sess *harnessSession.Session, compact CompactFunc) (string, error)
}{
	{
		name:     "ollama native",
		kind:     harnessSession.OllamaNative,
		urlVar:   &ollamaChatURL,
		toolCall: ollamaNativeToolCall,
		final:    ollamaNativeFinalAnswer,
		run: func(sess *harnessSession.Session, compact CompactFunc) (string, error) {
			return ollamaToolLoop(context.Background(), bufio.NewReader(strings.NewReader("")), "test-model", sess, compact)
		},
	},
	{
		name:     "vllm native",
		kind:     harnessSession.OpenAICompatNative,
		urlVar:   &vLLMChatURL,
		toolCall: vllmNativeToolCall,
		final:    vllmNativeFinalAnswer,
		run: func(sess *harnessSession.Session, compact CompactFunc) (string, error) {
			return openAiToolLoop(context.Background(), bufio.NewReader(strings.NewReader("")), "test-model", sess, vLLMChatURL, "", compact)
		},
	},
	{
		name:     "ollama envelope",
		kind:     harnessSession.Envelope,
		urlVar:   &ollamaChatURL,
		toolCall: func() string { return ollamaEnvelopeBody(envelopeToolCall) },
		final:    func() string { return ollamaEnvelopeBody(envelopeFinalAnswer) },
		run: func(sess *harnessSession.Session, compact CompactFunc) (string, error) {
			return nonNativeAgentCall(context.Background(), sess, bufio.NewReader(strings.NewReader("")), "Ollama", "test-model", compact)
		},
	},
}

// addFirstTurn gives sess one finished turn for a compaction to summarise.
func addFirstTurn(sess *harnessSession.Session) {
	sess.AppendUser("first question")
	sess.Messages = append(sess.Messages, harnessSession.Message{Role: "assistant", Content: firstTurnAnswer})
}

// twoTurnSession has one finished turn and a second user message waiting, the
// way AgentLoop leaves a session before it calls a loop.
func twoTurnSession(t *testing.T, kind harnessSession.Kind) *harnessSession.Session {
	t.Helper()

	sess := testSession(t, kind)
	addFirstTurn(sess)
	sess.AppendUser("second question")

	return sess
}

// nearlyFull is over the 75% compaction threshold, under the 90% stop.
const nearlyFull = harnessSession.DefaultContextLimit * 85 / 100

// compactTurnOne stands in for the cli compaction: it compacts turn one and
// rescales the measured size, and refuses once that is done.
func compactTurnOne(sess *harnessSession.Session) bool {
	if sess.IsCompacted() {
		return false
	}

	sess.AddCompaction(compactedMarker, 1)
	sess.RescalePromptTokens()

	return true
}

// A tool result pushes the next request past three quarters, so the loop
// compacts before it, and the later requests are cut from the compacted
// session.
func TestMidRunCompactionAppliesToTheNextRequest(t *testing.T) {
	bigName := strings.Repeat("x", 5_500)

	for _, loop := range midRunLoops {
		t.Run(loop.name, func(t *testing.T) {
			var log *requestLog
			log = recordingServer(t, loop.urlVar, func(call int) string {
				measured := promptCharsOf(t, log.all()[call-1]) / 4
				switch call {
				case 1:
					return withPromptTokens(strings.Replace(loop.toolCall(), unknownTool, bigName, 1), measured)
				case 2:
					return withPromptTokens(loop.toolCall(), measured)
				}

				return withPromptTokens(loop.final(), measured)
			})

			sess := testSession(t, loop.kind)
			sess.ContextLimit = harnessSession.DefaultContextLimit
			// A first turn of about half the window.
			sess.AppendUser("first question")
			sess.Messages = append(sess.Messages, harnessSession.Message{Role: "assistant", Content: firstTurnAnswer + " " + strings.Repeat("a", 14_000)})
			sess.AppendUser("second question")

			attempts, compactions := 0, 0

			out, err := loop.run(sess, func() bool {
				attempts++
				if compactTurnOne(sess) {
					compactions++
					return true
				}
				return false
			})
			if err != nil || out != "done" {
				t.Fatalf("run did not finish after compacting: out=%q err=%v", out, err)
			}
			// The envelope loop's longer system prompt leaves it just over
			// three quarters, so it tries once more and is refused.
			if compactions != 1 || attempts < 1 || attempts > 2 {
				t.Fatalf("compactions = %d of %d attempts, want 1 of 1 or 2", compactions, attempts)
			}

			bodies := log.all()
			if len(bodies) != 3 {
				t.Fatalf("provider requests = %d, want 3", len(bodies))
			}
			if !strings.Contains(bodies[0], firstTurnAnswer) || strings.Contains(bodies[0], compactedMarker) {
				t.Fatalf("request 1 should carry the full history:\n%s", bodies[0])
			}
			for i, body := range bodies[1:] {
				if !strings.Contains(body, compactedMarker) || strings.Contains(body, firstTurnAnswer) {
					t.Fatalf("request %d should carry the summary in place of turn one:\n%s", i+2, body)
				}
				// The summary rides in the system message, so the conversation
				// still opens with the user.
				roles, system := requestRoles(t, body)
				if len(roles) < 2 || roles[0] != "system" || roles[1] != "user" || !strings.Contains(system, compactedMarker) {
					t.Fatalf("request %d roles = %v, want system (with the summary) then user:\n%s", i+2, roles, body)
				}
			}

			// The model is now sent everything but turn one, whose summary is
			// in the system prompt instead, and that includes the final answer.
			sent := sess.ModelMessages()
			if got, want := len(sent), len(sess.Messages)-2; got != want {
				t.Fatalf("the model is sent %d messages, want %d", got, want)
			}
			if a, b := sent[len(sent)-1], sess.Messages[len(sess.Messages)-1]; a.Content != b.Content {
				t.Fatalf("final answer missing from what the model is sent: %q vs %q", a.Content, b.Content)
			}
		})
	}
}

// The estimate alone never stops a run's first request: it can be wrong, and a
// provider that really cannot take the request says so.
func TestFirstRequestAlwaysGoesOut(t *testing.T) {
	for _, loop := range midRunLoops {
		t.Run(loop.name, func(t *testing.T) {
			log := recordingServer(t, loop.urlVar, func(int) string {
				return withPromptTokens(loop.final(), overLimit)
			})

			sess := twoTurnSession(t, loop.kind)
			sess.ContextLimit = harnessSession.DefaultContextLimit
			sess.RecordPromptTokens(2 * overLimit)
			if !sess.WouldOverflow() {
				t.Fatal("setup: the estimate does not overflow the window")
			}

			attempts := 0

			out, err := loop.run(sess, func() bool { attempts++; return false })
			if err != nil || out != "done" {
				t.Fatalf("out=%q err=%v", out, err)
			}
			if attempts != 1 {
				t.Fatalf("compaction attempts = %d, want 1 before the first request", attempts)
			}
			if n := len(log.all()); n != 1 {
				t.Fatalf("provider requests = %d, want 1", n)
			}
		})
	}
}

// A refused compaction is not retried, and the run goes on while the request
// still fits.
func TestFailedMidRunCompactionKeepsRunGoing(t *testing.T) {
	for _, loop := range midRunLoops {
		t.Run(loop.name, func(t *testing.T) {
			log := recordingServer(t, loop.urlVar, func(call int) string {
				if call <= 2 {
					return withPromptTokens(loop.toolCall(), nearlyFull)
				}

				return loop.final()
			})

			sess := twoTurnSession(t, loop.kind)
			compactions := 0

			out, err := loop.run(sess, func() bool { compactions++; return false })
			if err != nil || out != "done" {
				t.Fatalf("out=%q err=%v", out, err)
			}
			if compactions != 1 {
				t.Fatalf("compactions = %d, want 1 attempt per run", compactions)
			}

			bodies := log.all()
			if len(bodies) != 3 {
				t.Fatalf("provider requests = %d, want 3", len(bodies))
			}
			for i, body := range bodies {
				if !strings.Contains(body, firstTurnAnswer) {
					t.Fatalf("request %d should still carry the full history:\n%s", i+1, body)
				}
			}
		})
	}
}

// A loop given no callback never compacts, which is what keeps compaction's
// own summary run from compacting itself.
func TestNoCallbackNoMidRunCompaction(t *testing.T) {
	for _, loop := range midRunLoops {
		t.Run(loop.name, func(t *testing.T) {
			log := recordingServer(t, loop.urlVar, func(call int) string {
				if call == 1 {
					return withPromptTokens(loop.toolCall(), nearlyFull)
				}

				return loop.final()
			})

			out, err := loop.run(twoTurnSession(t, loop.kind), nil)
			if err != nil || out != "done" {
				t.Fatalf("out=%q err=%v", out, err)
			}
			if n := len(log.all()); n != 2 {
				t.Fatalf("provider requests = %d, want 2", n)
			}
		})
	}
}

// Interrupting right after a first compaction in the middle of a run must put
// the notice where the model will see it, and the run must still be saved.
func TestAgentLoopInterruptAfterMidRunCompaction(t *testing.T) {
	sess := interruptEnv(t)
	addFirstTurn(sess)

	recordingServer(t, &ollamaChatURL, func(int) string {
		return withPromptTokens(ollamaNativeToolCall(), overLimit)
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	compacted := false

	_, err := AgentLoop(ctx, sess,
		dataTypes.AgentConfig{Provider: "Ollama", Model: "test-model", NativeToolCalling: true},
		"second question", bufio.NewReader(strings.NewReader("")),
		func() bool {
			ok := compactTurnOne(sess)
			compacted = compacted || ok
			// The user stops the run while it is compacting.
			cancel()
			return ok
		})
	if !errors.Is(err, ErrInterrupted) {
		t.Fatalf("err = %v, want ErrInterrupted", err)
	}
	if !compacted {
		t.Fatal("the run never compacted")
	}
	sent := sess.ModelMessages()
	if last := sent[len(sent)-1]; last.Kind != harnessSession.KindInterrupt || last.Content != harnessSession.InterruptedNotice {
		t.Fatalf("interrupt notice missing from what the model is sent: %+v", last)
	}

	loaded, err := harnessSession.Load(sess.UID)
	if err != nil {
		t.Fatalf("run was not saved after a mid-run compaction: %v", err)
	}
	if last := loaded.Messages[len(loaded.Messages)-1]; !loaded.IsCompacted() || last.Content != harnessSession.InterruptedNotice {
		t.Fatalf("saved session: compactions=%+v last=%+v", loaded.Compactions, last)
	}
}

func TestFitCountsToolResultsAppendedSinceTheMeasurement(t *testing.T) {
	for _, tc := range []struct {
		name        string
		resultChars int
		want        int
	}{
		{"a result that fills the window", 40_000, 1},
		{"a small result", 100, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sess := testSession(t, harnessSession.OllamaNative)
			sess.SystemPrompt = "sys"
			sess.ContextLimit = harnessSession.DefaultContextLimit
			addFirstTurn(sess)
			sess.AppendUser("second question")

			// Measured at 4 bytes a token, far under the threshold.
			sess.RecordPromptTokens(sess.EstimatePromptTokens())
			measured := sess.LastPromptTokens
			if measured >= overLimit*3/4 {
				t.Fatalf("setup: measured %d is already past the threshold", measured)
			}

			sess.Messages = append(sess.Messages,
				harnessSession.Message{Role: "assistant", ToolCalls: []harnessSession.ToolCall{{ID: "call_1", Name: "bash", Arguments: map[string]any{"command": "cat big.log"}}}},
				harnessSession.Message{Role: "tool", ToolCallID: "call_1", Content: strings.Repeat("o", tc.resultChars)},
			)

			attempts := 0
			fit := newContextFitter(sess, func() bool { attempts++; return false })
			_ = fit.beforeRequest()
			_ = fit.beforeRequest()

			if attempts != tc.want {
				t.Fatalf("compaction attempts = %d, want %d (measured %d, estimate now %d)", attempts, tc.want, measured, sess.EstimatePromptTokens())
			}
			if sess.LastPromptTokens != measured {
				t.Fatalf("LastPromptTokens changed from %d to %d", measured, sess.LastPromptTokens)
			}
		})
	}
}

// promptCharsOf is a request's message content size, which the scripted
// provider reports at 4 bytes a token.
func promptCharsOf(t *testing.T, body string) int {
	t.Helper()

	var req struct {
		Messages []struct {
			Content string `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal([]byte(body), &req); err != nil {
		t.Fatalf("decode request: %v", err)
	}

	n := 0
	for _, msg := range req.Messages {
		n += len(msg.Content)
	}

	return n
}

// The check counts a tool result appended after the last measurement.
func TestMidRunCompactionSeesAToolResultInEveryLoop(t *testing.T) {
	// An unknown tool's result repeats its name: a 5,500-byte result, under the cut.
	name := strings.Repeat("x", 5_500)

	for _, loop := range midRunLoops {
		t.Run(loop.name, func(t *testing.T) {
			var log *requestLog
			log = recordingServer(t, loop.urlVar, func(call int) string {
				if call == 1 {
					measured := promptCharsOf(t, log.all()[0]) / 4
					return withPromptTokens(strings.Replace(loop.toolCall(), unknownTool, name, 1), measured)
				}

				return loop.final()
			})

			sess := testSession(t, loop.kind)
			sess.SystemPrompt = "sys"
			sess.ContextLimit = harnessSession.DefaultContextLimit
			// A first turn of about half the window.
			sess.AppendUser("first question")
			sess.Messages = append(sess.Messages, harnessSession.Message{Role: "assistant", Content: firstTurnAnswer + " " + strings.Repeat("a", 18_000)})
			sess.AppendUser("second question")

			compactions := 0
			out, err := loop.run(sess, func() bool {
				compactions++
				return compactTurnOne(sess)
			})
			if err != nil || out != "done" {
				t.Fatalf("run: out=%q err=%v", out, err)
			}
			if compactions != 1 {
				t.Fatalf("compactions = %d, want 1: the tool result was appended after the measurement", compactions)
			}

			requests := log.all()
			if len(requests) != 2 {
				t.Fatalf("requests = %d, want 2", len(requests))
			}
			if _, system := requestRoles(t, requests[1]); !strings.Contains(system, compactedMarker) {
				t.Fatal("the request after the tool result was not cut from the compacted session")
			}
		})
	}
}
