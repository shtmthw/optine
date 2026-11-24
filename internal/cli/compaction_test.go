package cli

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/mattthew/optine/internal/harnessSession"
)

// stubSummarize answers summary requests with the replies in order and
// records each request's system prompt and prompt.
func stubSummarize(t *testing.T, replies ...string) *[][2]string {
	t.Helper()

	calls := new([][2]string)
	old := summarize
	summarize = func(_ context.Context, _, _, systemPrompt, prompt string) (string, error) {
		*calls = append(*calls, [2]string{systemPrompt, prompt})
		if len(*calls) > len(replies) {
			return "", errors.New("unexpected summary request")
		}
		return replies[len(*calls)-1], nil
	}
	t.Cleanup(func() { summarize = old })

	return calls
}

// addTurns appends user turns from..to, each answered after one bash call,
// the way the loops do.
func addTurns(sess *harnessSession.Session, from, to int) {
	for n := from; n <= to; n++ {
		turn := []harnessSession.Message{
			{Role: "assistant", ToolCalls: []harnessSession.ToolCall{{ID: fmt.Sprint("call_", n), Name: "bash", Arguments: map[string]any{"command": fmt.Sprint("echo ", n)}}}},
			{Role: "tool", ToolCallID: fmt.Sprint("call_", n), Content: fmt.Sprintf("output-%d", n)},
			{Role: "assistant", Content: fmt.Sprintf("answer-%d", n)},
		}

		sess.AppendUser(fmt.Sprintf("question-%d", n))
		sess.Messages = append(sess.Messages, turn...)
	}
}

// Each compaction sends one plain-text request with its own system prompt:
// the first covers the oldest 80% of the turns, the second the turns after
// the first's cutoff plus the first's summary, and they are numbered 1 and 2.
func TestCompactSessionSummarizesAsPlainText(t *testing.T) {
	calls := stubSummarize(t, "SUMMARY-ONE", "SUMMARY-TWO")

	sess := &harnessSession.Session{SystemPrompt: "use the bash tool"}
	addTurns(sess, 1, 5)

	if err := CompactSession(sess, "Ollama", "m", context.Background()); err != nil {
		t.Fatalf("first compaction: %v", err)
	}

	system, prompt := (*calls)[0][0], (*calls)[0][1]
	if system != compactionSystemPrompt {
		t.Fatalf("system prompt = %q, want the compaction one, not the session's", system)
	}
	for _, want := range []string{
		"[user]\nquestion-1\n",
		"(tool call) bash {\"command\":\"echo 1\"}\n",
		"[tool result]\noutput-1\n",
		"[assistant]\nanswer-4\n",
		compactionInstructions,
	} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("first prompt is missing %q:\n%s", want, prompt)
		}
	}
	if strings.Contains(prompt, "question-5") || strings.Contains(prompt, "previous compaction,") {
		t.Fatalf("first prompt covers turn 5 or a previous summary:\n%s", prompt)
	}

	addTurns(sess, 6, 10)

	if err := CompactSession(sess, "Ollama", "m", context.Background()); err != nil {
		t.Fatalf("second compaction: %v", err)
	}

	prompt = (*calls)[1][1]
	if !strings.Contains(prompt, "previous compaction, covering the conversation before the messages below:\n\nSUMMARY-ONE\n") {
		t.Fatalf("second prompt does not start from the first summary:\n%s", prompt)
	}
	for _, want := range []string{"question-5", "question-8", "answer-8"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("second prompt is missing %q:\n%s", want, prompt)
		}
	}
	for _, unwanted := range []string{"question-4", "question-9"} {
		if strings.Contains(prompt, unwanted) {
			t.Fatalf("second prompt has %q, outside turns 5-8:\n%s", unwanted, prompt)
		}
	}

	want := []harnessSession.Compaction{
		{Number: 1, Summary: "SUMMARY-ONE", ThroughTurn: 4},
		{Number: 2, Summary: "SUMMARY-TWO", ThroughTurn: 8},
	}
	if !slices.Equal(sess.Compactions, want) {
		t.Fatalf("compactions = %+v, want %+v", sess.Compactions, want)
	}
	if strings.Contains(sess.SystemPrompt, "SUMMARY") {
		t.Fatal("compaction changed the saved system prompt")
	}
}

// A compaction whose cutoff has not moved, or whose summary request fails,
// leaves the session's compactions as they were.
func TestCompactSessionLeavesCompactionsOnFailure(t *testing.T) {
	calls := stubSummarize(t)

	sess := &harnessSession.Session{}
	addTurns(sess, 1, 5)
	sess.AddCompaction("SUMMARY-ONE", 4)

	if err := CompactSession(sess, "Ollama", "m", context.Background()); err == nil || !strings.Contains(err.Error(), "nothing new to compact") {
		t.Fatalf("unmoved cutoff error = %v", err)
	}
	if len(*calls) != 0 {
		t.Fatal("an unmoved cutoff still sent a summary request")
	}

	addTurns(sess, 6, 10)
	if err := CompactSession(sess, "Ollama", "m", context.Background()); err == nil {
		t.Fatal("a failed summary request was not reported")
	}
	if len(sess.Compactions) != 1 {
		t.Fatalf("a failed summary request changed the compactions: %+v", sess.Compactions)
	}
}

// countingSummarize answers every summary request with SUMMARY-n, n counting
// the requests from 1, and records each request's prompt.
func countingSummarize(t *testing.T) *[]string {
	t.Helper()

	prompts := new([]string)
	old := summarize
	summarize = func(_ context.Context, _, _, _, prompt string) (string, error) {
		*prompts = append(*prompts, prompt)
		return fmt.Sprint("SUMMARY-", len(*prompts)), nil
	}
	t.Cleanup(func() { summarize = old })

	return prompts
}

// startTurn appends user turn n and its first tool call and result, the way
// a session looks when the loop compacts in the middle of that turn's run.
func startTurn(sess *harnessSession.Session, n int) {
	sess.AppendUser(fmt.Sprint("question-", n))
	sess.Messages = append(sess.Messages,
		harnessSession.Message{Role: "assistant", ToolCalls: []harnessSession.ToolCall{{ID: fmt.Sprint("call_", n), Name: "bash", Arguments: map[string]any{"command": fmt.Sprint("echo ", n)}}}},
		harnessSession.Message{Role: "tool", ToolCallID: fmt.Sprint("call_", n), Content: fmt.Sprint("output-", n)},
	)
}

// finishTurn appends the final answer of turn n.
func finishTurn(sess *harnessSession.Session, n int) {
	sess.Messages = append(sess.Messages, harnessSession.Message{Role: "assistant", Content: fmt.Sprint("answer-", n)})
}

// userLine is how user turn n appears in a compaction prompt; the newlines
// keep question-1 from matching question-10.
func userLine(n int) string {
	return fmt.Sprintf("[user]\nquestion-%d\n", n)
}

// mustCompact compacts sess and fails unless the new compaction covers
// messages 1 through want.
func mustCompact(t *testing.T, sess *harnessSession.Session, want int) {
	t.Helper()

	if err := CompactSession(sess, "Ollama", "m", context.Background()); err != nil {
		t.Fatalf("compaction through %d: %v", want, err)
	}
	if latest, _ := sess.LatestCompaction(); latest.ThroughTurn != want {
		t.Fatalf("compaction #%d covers messages 1-%d, want 1-%d", latest.Number, latest.ThroughTurn, want)
	}
}

// compactionCutoff takes the oldest 80%, moves at least one message past the
// latest compaction, and never reaches the newest message.
func TestCompactionCutoff(t *testing.T) {
	for _, tc := range []struct {
		name                string
		total, latest, want int
	}{
		{"no messages", 0, 0, -1},
		{"one message", 1, 0, 0},
		{"first compaction of two messages", 2, 0, 1},
		{"first compaction is the plain 80%", 10, 0, 8},
		{"first compaction where the 80% stalls", 6, 0, 4},
		{"mid-run after a compaction at five: the 80% of six is still 4", 6, 4, 5},
		{"the 80% stalls at eleven too", 11, 8, 9},
		{"before a message, after the last run's mid-run compaction", 7, 5, 6},
		{"the 80% wins when it is further ahead", 20, 4, 16},
		{"every message but the newest is compacted", 5, 4, 4},
		{"a rewind left every message compacted", 5, 5, 4},
		{"history shorter than the latest compaction", 3, 5, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := compactionCutoff(tc.total, tc.latest); got != tc.want {
				t.Fatalf("compactionCutoff(%d, %d) = %d, want %d", tc.total, tc.latest, got, tc.want)
			}
		})
	}

	for total := 0; total <= 300; total++ {
		for latest := 0; latest <= total+2; latest++ {
			got := compactionCutoff(total, latest)
			plain := total * 80 / 100

			if got >= total && total > 0 {
				t.Fatalf("compactionCutoff(%d, %d) = %d covers the newest message", total, latest, got)
			}
			if latest < total-1 && got <= latest {
				t.Fatalf("compactionCutoff(%d, %d) = %d does not move although messages %d-%d are uncompacted", total, latest, got, latest+1, total-1)
			}
			if latest >= total-1 && got > latest {
				t.Fatalf("compactionCutoff(%d, %d) = %d moves with only the newest message left", total, latest, got)
			}
			if total > 0 && got < plain {
				t.Fatalf("compactionCutoff(%d, %d) = %d covers less than the 80%% (%d)", total, latest, got, plain)
			}
			if latest == 0 && total > 0 && got != plain {
				t.Fatalf("first compaction of %d messages covers %d, want the plain 80%% (%d)", total, got, plain)
			}
		}
	}
}

// With nothing compacted yet, a compaction covers exactly the oldest 80%, as
// it did before compactions had to move past the latest one.
func TestCompactSessionFirstCompactionIsThe80Percent(t *testing.T) {
	prompts := countingSummarize(t)

	for n := 1; n <= 30; n++ {
		sess := &harnessSession.Session{}
		addTurns(sess, 1, n)
		requests := len(*prompts)

		err := CompactSession(sess, "Ollama", "m", context.Background())
		if n == 1 {
			if err == nil || !strings.Contains(err.Error(), "one or none") {
				t.Fatalf("one message: err = %v", err)
			}
			if len(*prompts) != requests {
				t.Fatal("one message still sent a summary request")
			}
			continue
		}
		if err != nil {
			t.Fatalf("%d messages: %v", n, err)
		}
		if got := sess.Compactions[0].ThroughTurn; got != n*80/100 {
			t.Fatalf("%d messages: compaction covers 1-%d, want 1-%d", n, got, n*80/100)
		}
	}
}

// The case that used to be refused: compacted before message 6 (1-4), then
// mid-run in message 6, where the 80% of six is still 4. It now covers
// message 5 too, summarized from the first summary plus message 5 alone,
// and the model carries on from message 6.
func TestCompactSessionMovesPastAStalled80Percent(t *testing.T) {
	prompts := countingSummarize(t)

	sess := &harnessSession.Session{SystemPrompt: "sys"}
	addTurns(sess, 1, 5)
	mustCompact(t, sess, 4)

	startTurn(sess, 6)
	mustCompact(t, sess, 5)

	prompt := (*prompts)[1]
	if !strings.Contains(prompt, "previous compaction, covering the conversation before the messages below:\n\nSUMMARY-1\n\n") {
		t.Fatalf("second prompt does not start from the first summary:\n%s", prompt)
	}
	for _, want := range []string{userLine(5), "[tool result]\noutput-5\n", "[assistant]\nanswer-5\n"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("second prompt is missing %q:\n%s", want, prompt)
		}
	}
	for _, unwanted := range []string{userLine(4), userLine(6), "output-6"} {
		if strings.Contains(prompt, unwanted) {
			t.Fatalf("second prompt has %q, outside message 5:\n%s", unwanted, prompt)
		}
	}

	want := []harnessSession.Compaction{
		{Number: 1, Summary: "SUMMARY-1", ThroughTurn: 4},
		{Number: 2, Summary: "SUMMARY-2", ThroughTurn: 5},
	}
	if !slices.Equal(sess.Compactions, want) {
		t.Fatalf("compactions = %+v, want %+v", sess.Compactions, want)
	}
	if err := sess.ValidateCompaction(); err != nil {
		t.Fatal(err)
	}
	if msgs := sess.ModelMessages(); len(msgs) != 3 || msgs[0].Content != "question-6" || msgs[2].Content != "output-6" {
		t.Fatalf("model messages = %+v, want message 6's run so far", msgs)
	}
	if !strings.HasSuffix(sess.ModelSystemPrompt(), "SUMMARY-2") {
		t.Fatalf("system prompt does not end with the latest summary:\n%s", sess.ModelSystemPrompt())
	}

	// Message 6 is the newest, so a second try in the same run has nothing
	// left to compact.
	if err := CompactSession(sess, "Ollama", "m", context.Background()); err == nil || !strings.Contains(err.Error(), "nothing new to compact") {
		t.Fatalf("second try in message 6's run: err = %v", err)
	}
	if len(*prompts) != 2 {
		t.Fatal("the refused try still sent a summary request")
	}
}

// compactAndCheck compacts sess the way selection.go does at one point of a
// run, labelled when, and checks the result against the history: refused
// only when every message but the newest is already compacted, and otherwise
// a new compaction past the latest, at least the oldest 80%, short of the
// newest message, summarized from exactly the messages it adds.
func compactAndCheck(t *testing.T, sess *harnessSession.Session, prompts *[]string, when string) {
	t.Helper()

	total := sess.TotalUserMessages
	latest, compacted := sess.LatestCompaction()
	count, requests := len(sess.Compactions), len(*prompts)

	err := CompactSession(sess, "Ollama", "m", context.Background())

	if latest.ThroughTurn >= total-1 {
		if err == nil {
			t.Fatalf("%s: compacted with no message but the newest left: %+v", when, sess.Compactions)
		}
		if len(*prompts) != requests || len(sess.Compactions) != count {
			t.Fatalf("%s: a refused compaction sent a request or changed the compactions", when)
		}
		return
	}
	if err != nil {
		t.Fatalf("%s: refused with messages %d-%d still uncompacted: %v", when, latest.ThroughTurn+1, total-1, err)
	}

	got, _ := sess.LatestCompaction()
	if got.Number != count+1 || len(sess.Compactions) != count+1 {
		t.Fatalf("%s: new compaction is #%d of %d, want #%d", when, got.Number, len(sess.Compactions), count+1)
	}
	if got.ThroughTurn <= latest.ThroughTurn || got.ThroughTurn >= total || got.ThroughTurn < total*80/100 {
		t.Fatalf("%s: compaction covers 1-%d of %d messages, latest covered 1-%d", when, got.ThroughTurn, total, latest.ThroughTurn)
	}

	prompt := (*prompts)[len(*prompts)-1]
	for n := latest.ThroughTurn + 1; n <= got.ThroughTurn; n++ {
		if !strings.Contains(prompt, userLine(n)) {
			t.Fatalf("%s: prompt is missing message %d:\n%s", when, n, prompt)
		}
	}
	for _, n := range []int{latest.ThroughTurn, got.ThroughTurn + 1} {
		if n >= 1 && strings.Contains(prompt, userLine(n)) {
			t.Fatalf("%s: prompt has message %d, outside %d-%d:\n%s", when, n, latest.ThroughTurn+1, got.ThroughTurn, prompt)
		}
	}
	if compacted && !strings.Contains(prompt, ":\n\n"+latest.Summary+"\n\n") {
		t.Fatalf("%s: prompt does not start from %s:\n%s", when, latest.Summary, prompt)
	}

	if err := sess.ValidateCompaction(); err != nil {
		t.Fatalf("%s: %v", when, err)
	}
	if msgs := sess.ModelMessages(); len(msgs) == 0 || msgs[0].Content != fmt.Sprint("question-", got.ThroughTurn+1) {
		t.Fatalf("%s: model messages do not start at message %d: %+v", when, got.ThroughTurn+1, msgs)
	}
}

// However often the window fills, before a message (on the history without
// it, as selection.go runs it) or mid-run (with it), a compaction is refused
// only when every message but the newest is already compacted.
func TestCompactSessionAlwaysProgressesUnderPressure(t *testing.T) {
	always := func(int) bool { return true }
	never := func(int) bool { return false }

	for _, tc := range []struct {
		name     string
		pre, mid func(run int) bool
		// finalThrough and compactions are the end state after 40 messages;
		// 0 skips the check.
		finalThrough, compactions int
	}{
		{"before and mid-run every message", always, always, 39, 39},
		{"before every message only", always, never, 38, 38},
		{"mid-run every message only", never, always, 39, 39},
		{"alternating", func(r int) bool { return r%2 == 0 }, func(r int) bool { return r%2 == 1 }, 0, 0},
		{"every third message, both", func(r int) bool { return r%3 == 0 }, func(r int) bool { return r%3 == 0 }, 0, 0},
		{"every fifth message, mid-run", never, func(r int) bool { return r%5 == 1 }, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prompts := countingSummarize(t)
			sess := &harnessSession.Session{SystemPrompt: "sys"}

			for run := 1; run <= 40; run++ {
				if tc.pre(run) {
					compactAndCheck(t, sess, prompts, fmt.Sprintf("before message %d", run))
				}
				startTurn(sess, run)
				if tc.mid(run) {
					compactAndCheck(t, sess, prompts, fmt.Sprintf("mid-run in message %d", run))
				}
				finishTurn(sess, run)
			}

			if tc.compactions == 0 {
				return
			}
			latest, _ := sess.LatestCompaction()
			if latest.ThroughTurn != tc.finalThrough || len(sess.Compactions) != tc.compactions {
				t.Fatalf("after 40 messages: %d compactions, latest covers 1-%d; want %d covering 1-%d",
					len(sess.Compactions), latest.ThroughTurn, tc.compactions, tc.finalThrough)
			}
		})
	}
}

// Compactions that moved one past a stalled 80% are dropped cleanly by a
// rewind, and compacting carries on from the one left.
func TestCompactSessionProgressSurvivesRewind(t *testing.T) {
	prompts := countingSummarize(t)

	sess := &harnessSession.Session{SystemPrompt: "sys"}
	addTurns(sess, 1, 5)
	mustCompact(t, sess, 4)
	startTurn(sess, 6)
	mustCompact(t, sess, 5)
	finishTurn(sess, 6)
	startTurn(sess, 7)
	mustCompact(t, sess, 6)
	finishTurn(sess, 7)

	// Back to before message 6: #3 covers it, #1 and #2 do not.
	sess.RewindTo(sess.UserTurns()[5])

	want := []harnessSession.Compaction{
		{Number: 1, Summary: "SUMMARY-1", ThroughTurn: 4},
		{Number: 2, Summary: "SUMMARY-2", ThroughTurn: 5},
	}
	if !slices.Equal(sess.Compactions, want) {
		t.Fatalf("compactions after the rewind = %+v, want %+v", sess.Compactions, want)
	}
	if err := sess.ValidateCompaction(); err != nil {
		t.Fatal(err)
	}

	// #2 already covers message 5, now the newest; nor can the new message
	// 6 be compacted mid-run, being the newest in turn.
	if err := CompactSession(sess, "Ollama", "m", context.Background()); err == nil || !strings.Contains(err.Error(), "nothing new to compact") {
		t.Fatalf("before the new message 6: err = %v", err)
	}
	startTurn(sess, 6)
	if err := CompactSession(sess, "Ollama", "m", context.Background()); err == nil || !strings.Contains(err.Error(), "nothing new to compact") {
		t.Fatalf("mid-run in the new message 6: err = %v", err)
	}
	finishTurn(sess, 6)
	if len(*prompts) != 3 {
		t.Fatalf("refused compactions sent summary requests: %d requests", len(*prompts))
	}

	startTurn(sess, 7)
	mustCompact(t, sess, 6)

	prompt := (*prompts)[3]
	if !strings.Contains(prompt, ":\n\nSUMMARY-2\n\n") || !strings.Contains(prompt, userLine(6)) || strings.Contains(prompt, userLine(5)) || strings.Contains(prompt, userLine(7)) {
		t.Fatalf("compaction after the rewind is not SUMMARY-2 plus message 6:\n%s", prompt)
	}
	if latest, _ := sess.LatestCompaction(); latest.Number != 3 {
		t.Fatalf("compaction after the rewind is #%d, want #3", latest.Number)
	}
}

// A session whose latest compaction already covers every message, or claims
// more messages than the history holds, is refused without a summary request
// rather than compacted again.
func TestCompactSessionRefusesWithNothingOlderThanTheNewest(t *testing.T) {
	for _, tc := range []struct {
		name          string
		turns, latest int
	}{
		{"every message but the newest is compacted", 5, 4},
		{"every message is compacted", 5, 5},
		{"history shorter than the latest compaction", 3, 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prompts := countingSummarize(t)

			sess := &harnessSession.Session{}
			addTurns(sess, 1, tc.turns)
			sess.AddCompaction("SUMMARY-0", tc.latest)

			err := CompactSession(sess, "Ollama", "m", context.Background())
			if err == nil || !strings.Contains(err.Error(), "nothing new to compact") {
				t.Fatalf("err = %v", err)
			}
			if len(*prompts) != 0 || len(sess.Compactions) != 1 {
				t.Fatal("a refused compaction sent a request or changed the compactions")
			}
		})
	}
}
