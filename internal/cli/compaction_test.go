package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math/rand/v2"
	"os"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/shtmthw/optine/internal/harnessCore"
	"github.com/shtmthw/optine/internal/harnessPermissions"
	"github.com/shtmthw/optine/internal/harnessSession"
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
// the first covers all but the newest fifth, by size, and the second the turns
// after the first's cutoff plus the first's summary. They are numbered 1 and 2.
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
	for _, want := range []string{"question-5", "question-9", "answer-9"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("second prompt is missing %q:\n%s", want, prompt)
		}
	}
	for _, unwanted := range []string{"question-4", "question-10"} {
		if strings.Contains(prompt, unwanted) {
			t.Fatalf("second prompt has %q, outside turns 5-9:\n%s", unwanted, prompt)
		}
	}

	want := []harnessSession.Compaction{
		{Number: 1, Summary: "SUMMARY-ONE", ThroughTurn: 4},
		{Number: 2, Summary: "SUMMARY-TWO", ThroughTurn: 9},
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

// countingSummarize replies SUMMARY-n to request n and records the prompts.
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

// startTurn appends turn n with one tool call and result, as mid-run.
func startTurn(sess *harnessSession.Session, n int) {
	sess.AppendUser(fmt.Sprint("question-", n))
	sess.Messages = append(sess.Messages,
		harnessSession.Message{Role: "assistant", ToolCalls: []harnessSession.ToolCall{{ID: fmt.Sprint("call_", n), Name: "bash", Arguments: map[string]any{"command": fmt.Sprint("echo ", n)}}}},
		harnessSession.Message{Role: "tool", ToolCallID: fmt.Sprint("call_", n), Content: fmt.Sprint("output-", n)},
	)
}

func finishTurn(sess *harnessSession.Session, n int) {
	sess.Messages = append(sess.Messages, harnessSession.Message{Role: "assistant", Content: fmt.Sprint("answer-", n)})
}

// userLine is turn n in a prompt; the newlines keep 1 from matching 10.
func userLine(n int) string {
	return fmt.Sprintf("[user]\nquestion-%d\n", n)
}

func mustCompact(t *testing.T, sess *harnessSession.Session, want int) {
	t.Helper()

	if err := CompactSession(sess, "Ollama", "m", context.Background()); err != nil {
		t.Fatalf("compaction through %d: %v", want, err)
	}
	if latest, _ := sess.LatestCompaction(); latest.ThroughTurn != want {
		t.Fatalf("compaction #%d covers messages 1-%d, want 1-%d", latest.Number, latest.ThroughTurn, want)
	}
}

func TestCompactionCutoff(t *testing.T) {
	even := func(n int) []int { return slices.Repeat([]int{100}, n) }

	for _, tc := range []struct {
		name          string
		total, latest int
		turns         []int
		window, want  int
	}{
		{"no messages", 0, 0, nil, 0, -1},
		{"one message", 1, 0, even(1), 0, 0},
		{"two messages", 2, 0, even(2), 0, 1},
		{"even messages keep the newest fifth", 10, 0, even(10), 0, 8},
		{"only uncompacted messages count towards the fifth", 20, 10, even(10), 0, 18},
		{"a large recent run is not kept", 10, 0, []int{100, 100, 100, 100, 100, 100, 100, 100, 9000, 100}, 0, 9},
		{"a large old run leaves room for the small ones after it", 5, 0, []int{9000, 100, 100, 100, 100}, 0, 1},
		{"the newest message is kept however large", 5, 0, []int{100, 100, 100, 100, 9000}, 0, 4},
		{"no more than a fifth of the window is kept", 100, 0, even(100), 2000, 96},
		{"it moves one past the latest compaction", 6, 4, even(2), 0, 5},
		{"every message but the newest is compacted", 5, 4, even(1), 0, 4},
		{"a rewind left every message compacted", 5, 5, nil, 0, 4},
		{"history shorter than the latest compaction", 3, 5, nil, 0, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := compactionCutoff(tc.total, tc.latest, tc.turns, tc.window); got != tc.want {
				t.Fatalf("cutoff = %d, want %d", got, tc.want)
			}
		})
	}

	rng := rand.New(rand.NewPCG(1, 2))
	for range 20000 {
		total, window := 1+rng.IntN(60), 500+rng.IntN(5000)
		latest := rng.IntN(total)
		turns := make([]int, total-latest)
		for i := range turns {
			turns[i] = rng.IntN(1 << rng.IntN(13))
		}

		got := compactionCutoff(total, latest, turns, window)
		if got >= total {
			t.Fatalf("total %d latest %d: cutoff %d covers the newest message", total, latest, got)
		}
		if latest < total-1 && got <= latest {
			t.Fatalf("total %d latest %d: cutoff %d does not move", total, latest, got)
		}

		size, kept := 0, 0
		for i, tokens := range turns {
			size += tokens
			if latest+i+1 > got {
				kept += tokens
			}
		}
		if newestOnly := got == total-1; !newestOnly && (kept > window/5 || kept > size/5) {
			t.Fatalf("total %d latest %d window %d turns %v: cutoff %d keeps %d of %d", total, latest, window, turns, got, kept, size)
		}
	}
}

func TestCompactSessionFirstCompactionKeepsTheNewestFifth(t *testing.T) {
	prompts := countingSummarize(t)

	for n := 1; n <= 30; n++ {
		sess := &harnessSession.Session{}
		addTurns(sess, 1, n)
		requests := len(*prompts)

		err := CompactSession(sess, "Ollama", "m", context.Background())
		if n == 1 {
			if !errors.Is(err, ErrNothingToCompact) {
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
		// The turns are about the same size, so it keeps a fifth of them, give or take one.
		if got := sess.Compactions[0].ThroughTurn; got < n*80/100 || got > n*80/100+1 || got >= n {
			t.Fatalf("%d messages: compaction covers 1-%d, want about 1-%d", n, got, n*80/100)
		}
	}
}

// Compacted through 4, the mid-run compaction in message 6 covers message 5
// and nothing more.
func TestCompactSessionMovesOnMidRun(t *testing.T) {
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

	// Message 6 is the newest, so nothing is left for a second try.
	if err := CompactSession(sess, "Ollama", "m", context.Background()); err == nil || !strings.Contains(err.Error(), "nothing new to compact") {
		t.Fatalf("second try in message 6's run: err = %v", err)
	}
	if len(*prompts) != 2 {
		t.Fatal("the refused try still sent a summary request")
	}
}

// compactAndCheck compacts as selection.go would and checks the result: refused
// only when nothing older than the newest message is left, otherwise past the
// latest cutoff and built from exactly the messages it adds.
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

// Before a message or mid-run, however often the window fills, compaction is
// refused only when nothing older than the newest message is left.
func TestCompactSessionAlwaysProgressesUnderPressure(t *testing.T) {
	always := func(int) bool { return true }
	never := func(int) bool { return false }

	for _, tc := range []struct {
		name     string
		pre, mid func(run int) bool
		// End state after 40 messages; 0 skips the check.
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

	// #2 covers message 5, now the newest; the new message 6 is newest in turn.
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

// windowSummarize is a provider with a window of window tokens: it rejects a
// request leaving under a quarter for the reply and answers SUMMARY-n.
func windowSummarize(t *testing.T, window int) *[]string {
	t.Helper()

	return windowSummarizeReplying(t, window, func(n int) string { return fmt.Sprint("SUMMARY-", n) })
}

func windowSummarizeReplying(t *testing.T, window int, reply func(n int) string) *[]string {
	t.Helper()

	prompts := new([]string)
	old := summarize
	summarize = func(_ context.Context, _, _, system, prompt string) (string, error) {
		*prompts = append(*prompts, prompt)
		if tokens := (len(system) + len(prompt)) / compactionCharsPerToken; tokens > window-window/4 {
			return "", fmt.Errorf("context length exceeded: a %d-token request leaves no room for a reply in %d", tokens, window)
		}
		return reply(len(*prompts)), nil
	}
	t.Cleanup(func() { summarize = old })

	return prompts
}

// A part's over-long summary is cut down before the next part's request.
func TestCompactSessionCutsALongSummaryBetweenRequests(t *testing.T) {
	const window = 4096
	long := func(n int) string {
		return fmt.Sprintf("rolling-start-%d %s rolling-end-%d", n, strings.Repeat("r", 20_000), n)
	}
	prompts := windowSummarizeReplying(t, window, long)

	sess := &harnessSession.Session{SystemPrompt: "sys", ContextLimit: window}
	for n := 1; n <= 30; n++ {
		sess.AppendUser(fmt.Sprint("question-", n))
		sess.Messages = append(sess.Messages, harnessSession.Message{Role: "assistant", Content: strings.Repeat("a", 1500)})
	}

	mustCompact(t, sess, 28) // a fifth of the window is about two messages

	// The parts, then a shortening request whose reply is no shorter.
	parts := len(*prompts) - 1
	if parts < 3 || strings.Contains((*prompts)[parts], transcriptHeading) {
		t.Fatalf("summary requests = %d, want several parts and a shortening request", len(*prompts))
	}
	for i, prompt := range (*prompts)[1:parts] {
		if !strings.Contains(prompt, previousSummaryHeading+fmt.Sprintf("rolling-start-%d", i+1)) ||
			!strings.Contains(prompt, fmt.Sprintf("rolling-end-%d", i+1)) ||
			!strings.Contains(prompt, "bytes cut here for the summary request") {
			t.Fatalf("request %d does not carry request %d's summary cut down", i+2, i+1)
		}
	}
	if latest, _ := sess.LatestCompaction(); latest.Summary != long(parts) {
		t.Fatal("the compaction does not keep the last part's summary whole")
	}
}

func TestCompactionBudgetFor(t *testing.T) {
	fixedBytes := len(compactionSystemPrompt) + len(previousSummaryHeading) + len(transcriptHeading) + len(compactionInstructions) + len(summaryLengthLine) + 16

	for _, window := range []int{1500, 2048, 4096, harnessSession.DefaultContextLimit, 32_768, 131_072, 1_000_000} {
		b, err := compactionBudgetFor(window)
		if err != nil {
			t.Fatalf("window %d: %v", window, err)
		}

		if b.summary+b.entry != b.input || b.input < minCompactionInput || b.entry <= 0 || b.summary <= 0 {
			t.Fatalf("window %d: budget %+v does not split its input", window, b)
		}
		if requestTokens := (fixedBytes+b.input)/compactionCharsPerToken + 1; requestTokens+min(window/4, 8192)+window/10 > window {
			t.Fatalf("window %d: the largest request (%d tokens) leaves too little room for the reply", window, requestTokens)
		}
		if b.words <= 0 || b.words > 1500 {
			t.Fatalf("window %d: asks for %d words", window, b.words)
		}
	}

	if _, err := compactionBudgetFor(1000); err == nil || !strings.Contains(err.Error(), "too small") {
		t.Fatalf("a 1000-token window: err = %v", err)
	}

	def, _ := compactionBudgetFor(harnessSession.DefaultContextLimit)
	if unset, err := compactionBudgetFor(0); err != nil || unset != def {
		t.Fatalf("an unset context limit: budget %+v err %v, want the default window's %+v", unset, err, def)
	}
}

func TestClip(t *testing.T) {
	if got := clip("short", 10); got != "short" {
		t.Fatalf("clip of a short text = %q", got)
	}
	if got := clip("exactly", 7); got != "exactly" {
		t.Fatalf("clip at the exact length = %q", got)
	}

	long := "START" + strings.Repeat("m", 10_000) + "END"
	got := clip(long, 500)
	if len(got) > 500 || !strings.HasPrefix(got, "START") || !strings.HasSuffix(got, "END") {
		t.Fatalf("clip of a long text: %d bytes, %q...%q", len(got), got[:10], got[len(got)-10:])
	}
	if !strings.Contains(got, fmt.Sprintf("of %d bytes cut here", len(long))) {
		t.Fatalf("clip has no note saying what was cut:\n%s", got)
	}

	// Multi-byte text at every limit, including ones too small for the note.
	text := strings.Repeat("日本語のテキスト é ✓ ", 200)
	for limit := 0; limit <= 600; limit++ {
		got := clip(text, limit)
		if len(got) > limit {
			t.Fatalf("limit %d: %d bytes", limit, len(got))
		}
		if !utf8.ValidString(got) {
			t.Fatalf("limit %d: cut a character in half: %q", limit, got)
		}
		if !strings.HasPrefix(text, got[:strings.Index(got+"\n[...", "\n[...")]) {
			t.Fatalf("limit %d: the kept start is not the text's start", limit)
		}
	}
}

// A message bigger than the window, which used to block every compaction,
// now compacts; only the summary request is cut down, not the history.
func TestCompactSessionCompactsAMessageBiggerThanTheWindow(t *testing.T) {
	const window = harnessSession.DefaultContextLimit
	prompts := windowSummarize(t, window)

	sess := &harnessSession.Session{SystemPrompt: "sys", ContextLimit: window}

	// 60 KB pasted, then three bash outputs at bash's own 64 KB limit.
	sess.AppendUser("question-1 " + strings.Repeat("p", 60_000))
	for i := 1; i <= 3; i++ {
		id := fmt.Sprint("big_", i)
		sess.Messages = append(sess.Messages,
			harnessSession.Message{Role: "assistant", ToolCalls: []harnessSession.ToolCall{{ID: id, Name: "bash", Arguments: map[string]any{"command": "cat big.log"}}}},
			harnessSession.Message{Role: "tool", ToolCallID: id, Content: fmt.Sprintf("log-start-%d %s log-end-%d", i, strings.Repeat("o", 64*1024), i)},
		)
	}
	finishTurn(sess, 1)
	addTurns(sess, 2, 5)

	before := len(sess.Messages[2].Content)

	// The small messages after the huge one fit in the kept fifth.
	mustCompact(t, sess, 1)

	all := strings.Join(*prompts, "\n")
	for _, want := range []string{"[user]\nquestion-1 ppp", "log-start-1", "log-end-1", "log-start-3", "log-end-3", "bytes cut here for the summary request"} {
		if !strings.Contains(all, want) {
			t.Fatalf("summary requests are missing %q", want)
		}
	}
	if strings.Contains(all, userLine(2)) {
		t.Fatal("message 2, which is kept, went into a summary request")
	}
	if len(sess.Messages[2].Content) != before || sess.Messages[0].Content != "question-1 "+strings.Repeat("p", 60_000) {
		t.Fatal("compaction changed the saved history")
	}
	if msgs := sess.ModelMessages(); len(msgs) == 0 || msgs[0].Content != "question-2" {
		t.Fatalf("model messages do not start at message 2: %+v", msgs)
	}
}

func TestCompactSessionClipsToolOutputAndArguments(t *testing.T) {
	prompts := countingSummarize(t)

	sess := &harnessSession.Session{SystemPrompt: "sys"}
	sess.AppendUser("question-1")
	sess.Messages = append(sess.Messages,
		harnessSession.Message{Role: "assistant", ToolCalls: []harnessSession.ToolCall{{ID: "w", Name: "write_file", Arguments: map[string]any{"path": "big.go", "content": strings.Repeat("c", 50_000)}}}},
		harnessSession.Message{Role: "tool", ToolCallID: "w", Content: "wrote big.go"},
		harnessSession.Message{Role: "assistant", ToolCalls: []harnessSession.ToolCall{{ID: "r", Name: "read_file", Arguments: map[string]any{"path": "big.go"}}}},
		harnessSession.Message{Role: "tool", ToolCallID: "r", Content: "file-start " + strings.Repeat("c", 50_000) + " file-end"},
	)
	finishTurn(sess, 1)
	addTurns(sess, 2, 2)

	mustCompact(t, sess, 1)

	prompt := (*prompts)[0]
	writeLine := prompt[strings.Index(prompt, "(tool call) write_file "):]
	writeLine = writeLine[:strings.Index(writeLine, "\n[tool result]")]
	if len(writeLine) > len("(tool call) write_file ")+maxTranscriptToolArgs+2 || !strings.Contains(writeLine, `"content":"ccc`) {
		t.Fatalf("write_file arguments not cut to %d bytes: %d bytes", maxTranscriptToolArgs, len(writeLine))
	}

	readResult := prompt[strings.Index(prompt, "[tool result]\nfile-start"):]
	readResult = readResult[:strings.Index(readResult, "\n\n[assistant]")]
	if len(readResult) > len("[tool result]\n")+maxTranscriptToolResult || !strings.HasSuffix(readResult, "file-end") {
		t.Fatalf("read_file result not cut to %d bytes keeping its end: %d bytes", maxTranscriptToolResult, len(readResult))
	}

	for _, short := range []string{"[tool result]\nwrote big.go\n", `(tool call) read_file {"path":"big.go"}` + "\n"} {
		if !strings.Contains(prompt, short) {
			t.Fatalf("short tool text %q was not kept as it is:\n%s", short, prompt)
		}
	}
}

// A long transcript is split across requests: each message goes into exactly
// one, in order, and every request fits.
func TestCompactSessionSplitsALongHistoryAcrossRequests(t *testing.T) {
	const window = 4096
	prompts := windowSummarize(t, window)

	sess := &harnessSession.Session{SystemPrompt: "sys", ContextLimit: window}
	addTurns(sess, 1, 5)
	sess.AddCompaction("EARLIER-SUMMARY", 4)
	for n := 6; n <= 60; n++ {
		sess.AppendUser(fmt.Sprint("question-", n))
		sess.Messages = append(sess.Messages,
			harnessSession.Message{Role: "assistant", ToolCalls: []harnessSession.ToolCall{{ID: fmt.Sprint("call_", n), Name: "bash", Arguments: map[string]any{"command": "make test"}}}},
			harnessSession.Message{Role: "tool", ToolCallID: fmt.Sprint("call_", n), Content: strings.Repeat("t", 1500)},
		)
		finishTurn(sess, n)
	}

	// A fifth of the window is about two messages.
	mustCompact(t, sess, 58)

	if len(*prompts) < 5 {
		t.Fatalf("summary requests = %d, want the 54 messages split across several", len(*prompts))
	}

	budget, _ := compactionBudgetFor(window)
	lengthLine := fmt.Sprintf(summaryLengthLine, budget.words)

	last := 0
	for n := 5; n <= 58; n++ {
		in := -1
		for i, prompt := range *prompts {
			if strings.Contains(prompt, userLine(n)) {
				if in >= 0 {
					t.Fatalf("message %d went into requests %d and %d", n, in+1, i+1)
				}
				in = i
			}
		}
		if in < 0 {
			t.Fatalf("message %d went into no request", n)
		}
		if in < last {
			t.Fatalf("message %d went into request %d, before message %d's request %d", n, in+1, n-1, last+1)
		}
		last = in
	}

	for i, prompt := range *prompts {
		previous := "EARLIER-SUMMARY"
		if i > 0 {
			previous = fmt.Sprint("SUMMARY-", i)
		}
		if !strings.Contains(prompt, previousSummaryHeading+previous+"\n\n") {
			t.Fatalf("request %d does not start from %s:\n%s", i+1, previous, prompt)
		}
		if !strings.HasSuffix(prompt, lengthLine) {
			t.Fatalf("request %d does not end with the length line", i+1)
		}
		for _, outside := range []int{4, 59} {
			if strings.Contains(prompt, userLine(outside)) {
				t.Fatalf("request %d has message %d, outside 5-58", i+1, outside)
			}
		}
	}

	latest, _ := sess.LatestCompaction()
	if want := fmt.Sprint("SUMMARY-", len(*prompts)); latest.Summary != want || latest.Number != 2 {
		t.Fatalf("compaction = #%d %q, want #2 with the last request's summary %q", latest.Number, latest.Summary, want)
	}
}

// One large recent run used to be kept because it was among the newest 20% of
// the messages, so the window stayed nearly full after the first compaction.
func TestCompactSessionOneLargeRecentRunTakesOneCompaction(t *testing.T) {
	const window = harnessSession.DefaultContextLimit
	countingSummarize(t)

	sess := &harnessSession.Session{SystemPrompt: "sys", ContextLimit: window}
	addTurns(sess, 1, 17)
	sess.AppendUser("question-18")
	sess.Messages = append(sess.Messages, harnessSession.Message{Role: "assistant", Content: strings.Repeat("x", 4*window*8/10)})
	addTurns(sess, 19, 20)

	if full, _ := sess.NearlyFull(); !full {
		t.Fatal("the session should start nearly full")
	}
	mustCompact(t, sess, 18)
	if full, _ := sess.NearlyFull(); full {
		t.Fatalf("still nearly full after one compaction: %d of %d tokens", sess.EstimatePromptTokens(), window)
	}
}

func TestCompactSessionCutsAnOversizedPreviousSummary(t *testing.T) {
	const window = harnessSession.DefaultContextLimit
	prompts := windowSummarize(t, window)

	sess := &harnessSession.Session{SystemPrompt: "sys", ContextLimit: window}
	addTurns(sess, 1, 5)
	sess.AddCompaction("summary-start "+strings.Repeat("s", 50_000)+" summary-end", 4)
	addTurns(sess, 6, 10)

	mustCompact(t, sess, 9)

	first := (*prompts)[0]
	for _, want := range []string{previousSummaryHeading + "summary-start", "summary-end", "bytes cut here for the summary request", userLine(5), userLine(9)} {
		if !strings.Contains(first, want) {
			t.Fatalf("first request is missing %q", want)
		}
	}
}

func TestCompactSessionSplitFailureRecordsNothing(t *testing.T) {
	longSession := func() *harnessSession.Session {
		sess := &harnessSession.Session{SystemPrompt: "sys", ContextLimit: 4096}
		for n := 1; n <= 30; n++ {
			addTurn := func() {
				sess.AppendUser(fmt.Sprint("question-", n))
				sess.Messages = append(sess.Messages, harnessSession.Message{Role: "assistant", Content: strings.Repeat("a", 1500)})
			}
			addTurn()
		}
		return sess
	}

	t.Run("a request fails", func(t *testing.T) {
		calls := 0
		old := summarize
		summarize = func(context.Context, string, string, string, string) (string, error) {
			calls++
			if calls == 2 {
				return "", errors.New("provider down")
			}
			return fmt.Sprint("SUMMARY-", calls), nil
		}
		t.Cleanup(func() { summarize = old })

		sess := longSession()
		if err := CompactSession(sess, "Ollama", "m", context.Background()); err == nil || !strings.Contains(err.Error(), "provider down") {
			t.Fatalf("err = %v", err)
		}
		if calls != 2 || len(sess.Compactions) != 0 {
			t.Fatalf("calls = %d, compactions = %+v; want 2 and none", calls, sess.Compactions)
		}
	})

	t.Run("cancelled between requests", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		calls := 0
		old := summarize
		summarize = func(ctx context.Context, _, _, _, _ string) (string, error) {
			calls++
			if err := ctx.Err(); err != nil {
				return "", err
			}
			cancel() // Esc while the first request runs
			return "SUMMARY-1", nil
		}
		t.Cleanup(func() { summarize = old })

		sess := longSession()
		if err := CompactSession(sess, "Ollama", "m", ctx); !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		if calls != 2 || len(sess.Compactions) != 0 {
			t.Fatalf("calls = %d, compactions = %+v; want 2 and none", calls, sess.Compactions)
		}
	})
}

func TestCompactSessionRefusesATooSmallWindow(t *testing.T) {
	prompts := countingSummarize(t)

	sess := &harnessSession.Session{ContextLimit: 1000}
	addTurns(sess, 1, 5)

	if err := CompactSession(sess, "Ollama", "m", context.Background()); err == nil || !strings.Contains(err.Error(), "too small") {
		t.Fatalf("err = %v", err)
	}
	if len(*prompts) != 0 || len(sess.Compactions) != 0 {
		t.Fatal("a refused compaction sent a request or recorded a compaction")
	}
}

func TestCompactSessionRescalesTheMeasuredSize(t *testing.T) {
	countingSummarize(t)

	sess := &harnessSession.Session{SystemPrompt: "sys", ContextLimit: harnessSession.DefaultContextLimit}
	for n := 1; n <= 10; n++ {
		sess.AppendUser(fmt.Sprint("question-", n))
		sess.Messages = append(sess.Messages, harnessSession.Message{Role: "assistant", Content: strings.Repeat("a", 3000)})
	}
	sess.RecordPromptTokens(8000)
	if full, _ := sess.NearlyFull(); !full {
		t.Fatal("setup: not nearly full")
	}

	just := false
	if err := compactSession(sess, "Ollama", "m", context.Background(), &just); err != nil {
		t.Fatal(err)
	}

	if sess.LastPromptTokens == 0 || sess.LastPromptTokens != sess.EstimatePromptTokens() || sess.LastPromptTokens >= 8000 {
		t.Fatalf("LastPromptTokens = %d after compacting, estimate %d; want the smaller history at the measured ratio", sess.LastPromptTokens, sess.EstimatePromptTokens())
	}
	if full, _ := sess.NearlyFull(); full {
		t.Fatalf("still nearly full after compacting 8 of 10 turns: %d", sess.LastPromptTokens)
	}
}

// scriptedSummarize answers request n with replies[n-1], a string or an error.
func scriptedSummarize(t *testing.T, replies ...any) *[]string {
	t.Helper()

	prompts := new([]string)
	old := summarize
	summarize = func(_ context.Context, _, _, _, prompt string) (string, error) {
		*prompts = append(*prompts, prompt)
		if len(*prompts) > len(replies) {
			return "", errors.New("unexpected summary request")
		}
		if err, ok := replies[len(*prompts)-1].(error); ok {
			return "", err
		}
		return replies[len(*prompts)-1].(string), nil
	}
	t.Cleanup(func() { summarize = old })

	return prompts
}

func TestCompactSessionRetriesACutOffSummaryAtHalfLength(t *testing.T) {
	prompts := scriptedSummarize(t, harnessCore.ErrSummaryCutOff, "SHORTER")

	sess := &harnessSession.Session{}
	addTurns(sess, 1, 5)
	mustCompact(t, sess, 4)

	budget, _ := compactionBudgetFor(0)
	if len(*prompts) != 2 || !strings.HasSuffix((*prompts)[0], fmt.Sprintf(summaryLengthLine, budget.words)) || !strings.HasSuffix((*prompts)[1], fmt.Sprintf(summaryLengthLine, budget.words/2)) {
		t.Fatalf("requests = %d, want the second asking for %d words instead of %d", len(*prompts), budget.words/2, budget.words)
	}
	if sess.Compactions[0].Summary != "SHORTER" {
		t.Fatalf("summary = %q", sess.Compactions[0].Summary)
	}
}

func TestCompactSessionFailsOnASummaryCutOffTwice(t *testing.T) {
	scriptedSummarize(t, harnessCore.ErrSummaryCutOff, harnessCore.ErrSummaryCutOff)

	sess := &harnessSession.Session{}
	addTurns(sess, 1, 5)

	if err := CompactSession(sess, "Ollama", "m", context.Background()); !errors.Is(err, harnessCore.ErrSummaryCutOff) {
		t.Fatalf("err = %v, want ErrSummaryCutOff", err)
	}
	if len(sess.Compactions) != 0 {
		t.Fatal("a cut-off summary was saved")
	}
}

// The original is kept if shortening fails or comes back no shorter.
func TestCompactSessionShortensALongSummary(t *testing.T) {
	budget, _ := compactionBudgetFor(0)
	long := "LONG " + strings.Repeat("s", budget.longest)

	for _, tc := range []struct {
		name    string
		shorten any
		want    string
	}{
		{"shortened", "SHORT", "SHORT"},
		{"shortening fails", errors.New("provider down"), long},
		{"comes back no shorter", long + " more", long},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prompts := scriptedSummarize(t, long, tc.shorten)

			sess := &harnessSession.Session{}
			addTurns(sess, 1, 5)
			mustCompact(t, sess, 4)

			if len(*prompts) != 2 || !strings.Contains((*prompts)[1], fmt.Sprintf("under about %d words", budget.words)) || !strings.Contains((*prompts)[1], "LONG ") {
				t.Fatalf("no shortening request with the summary in it: %d requests", len(*prompts))
			}
			if got := sess.Compactions[0].Summary; got != tc.want {
				t.Fatalf("saved %d bytes, want %d", len(got), len(tc.want))
			}
		})
	}

	prompts := scriptedSummarize(t, "fits")
	sess := &harnessSession.Session{}
	addTurns(sess, 1, 5)
	mustCompact(t, sess, 4)
	if len(*prompts) != 1 {
		t.Fatal("a summary that fits was sent to be shortened")
	}
}

func TestTranscriptEntryReadsEnvelopeReplies(t *testing.T) {
	call, _ := json.Marshal(map[string]any{"type": "tool_call", "tool": "write_file", "arguments": map[string]any{"path": "big.go", "content": strings.Repeat("c", 50_000)}})
	entry := transcriptEntry(harnessSession.EnvelopeReply(string(call)), 10_000)
	if !strings.HasPrefix(entry, "[assistant]\n(tool call) write_file {") || len(entry) > len("[assistant]\n(tool call) write_file ")+maxTranscriptToolArgs+4 {
		t.Fatalf("envelope tool call entry is %d bytes:\n%.200s", len(entry), entry)
	}

	answer := transcriptEntry(harnessSession.EnvelopeReply(`{"type":"final_answer","content":"All done."}`), 10_000)
	if answer != "[assistant]\nAll done.\n\n" {
		t.Fatalf("envelope final answer entry = %q", answer)
	}

	broken := transcriptEntry(harnessSession.EnvelopeReply(`not json`), 10_000)
	if broken != "[assistant]\nnot json\n\n" {
		t.Fatalf("an unparsable envelope reply = %q, want it as it is", broken)
	}
}

func TestCompactSessionRefusalsAreErrNothingToCompact(t *testing.T) {
	prompts := countingSummarize(t)

	one := &harnessSession.Session{}
	addTurns(one, 1, 1)
	compacted := &harnessSession.Session{}
	addTurns(compacted, 1, 5)
	compacted.AddCompaction("S", 4)

	for name, sess := range map[string]*harnessSession.Session{"one message": one, "nothing new": compacted} {
		if err := CompactSession(sess, "Ollama", "m", context.Background()); !errors.Is(err, ErrNothingToCompact) {
			t.Fatalf("%s: err = %v", name, err)
		}
	}
	if len(*prompts) != 0 {
		t.Fatal("a refusal sent a request")
	}
}

func captureLog(t *testing.T) *strings.Builder {
	t.Helper()

	out := new(strings.Builder)
	log.SetOutput(out)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	return out
}

func TestCompactSessionSaveFailureStillCounts(t *testing.T) {
	countingSummarize(t)
	logged := captureLog(t)

	old := harnessPermissions.AuthPath
	harnessPermissions.AuthPath = "" // the save fails
	t.Cleanup(func() { harnessPermissions.AuthPath = old })

	sess := &harnessSession.Session{RunCount: 1}
	addTurns(sess, 1, 5)
	just := false

	if err := compactSession(sess, "Ollama", "m", context.Background(), &just); err != nil {
		t.Fatalf("err = %v, want success", err)
	}
	if len(sess.Compactions) != 1 || !just || !strings.Contains(logged.String(), "Session compacted, but it could not be saved") {
		t.Fatalf("compactions=%d just=%v log=%q", len(sess.Compactions), just, logged.String())
	}
}

// A normal refusal is not logged.
func TestLogAutoCompactionError(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{fmt.Errorf("%w: messages 1-4 are already compacted", ErrNothingToCompact), ""},
		{fmt.Errorf("summary request: %w", context.Canceled), "Compaction cancelled."},
		{errors.New("provider down"), "Compaction failed: provider down"},
	} {
		logged := captureLog(t)
		logAutoCompactionError(tc.err)
		if got := logged.String(); (tc.want == "") != (got == "") || !strings.Contains(got, tc.want) {
			t.Fatalf("%v: logged %q, want %q", tc.err, got, tc.want)
		}
	}
}
