package harnessSession

import (
	"slices"
	"strings"
	"testing"
)

// rewindHistory is two runs of the envelope protocol plus an interrupted run:
// every kind of user-role plumbing sits between the real user messages. It is
// written the way files stored it before message kinds, then classified the
// way Load does, so these tests also hold for old sessions.
func rewindHistory() []Message {
	return legacyMessages([]Message{
		{Role: "user", Content: "first"}, // 0: turn 1
		{Role: "assistant", Content: `{"type":"tool_call","tool":"bash","arguments":{}}`}, // 1
		{Role: "user", Content: "TOOL_RESULT\ntool: bash\n\nresult:\nok"},                 // 2: tool result
		{Role: "user", Content: envelopeRetryPrefix + " try again"},                       // 3: retry notice
		{Role: "assistant", Content: `{"type":"final_answer","content":"done"}`},          // 4
		{Role: "user", Content: "second"},                                                 // 5: turn 2
		{Role: "user", Content: InterruptedNotice},                                        // 6: interrupt marker
		{Role: "user", Content: "third"},                                                  // 7: turn 3
		{Role: "assistant", Content: `{"type":"final_answer","content":"bye"}`},           // 8
	})
}

func TestUserTurnsSkipsPlumbing(t *testing.T) {
	sess := &Session{Messages: rewindHistory(), TotalUserMessages: 3}

	want := []UserTurn{
		{Number: 1, Index: 0, Content: "first"},
		{Number: 2, Index: 5, Content: "second"},
		{Number: 3, Index: 7, Content: "third"},
	}
	if got := sess.UserTurns(); !slices.Equal(got, want) {
		t.Fatalf("UserTurns = %+v, want %+v", got, want)
	}

	if (*Session)(nil).UserTurns() != nil {
		t.Fatal("a nil session has no turns")
	}
}

// RewindTo keeps everything before the turn and resets the user message count
// that numbers the next run's snapshots.
func TestRewindToCutsHistoryAndCount(t *testing.T) {
	sess := &Session{Messages: rewindHistory(), TotalUserMessages: 3}

	sess.RewindTo(sess.UserTurns()[1])

	if !slices.EqualFunc(sess.Messages, rewindHistory()[:5], messagesEqual) {
		t.Fatalf("messages = %+v, want the first run only", sess.Messages)
	}
	if sess.TotalUserMessages != 1 {
		t.Fatalf("TotalUserMessages = %d, want 1", sess.TotalUserMessages)
	}

	sess.RewindTo(sess.UserTurns()[0])
	if len(sess.Messages) != 0 || sess.TotalUserMessages != 0 {
		t.Fatalf("rewinding the first message left %d messages, count %d", len(sess.Messages), sess.TotalUserMessages)
	}
}

// TranscriptBefore shows the conversation as it reads once rewound to index,
// without touching the history itself.
func TestTranscriptBeforeLeavesHistoryAlone(t *testing.T) {
	sess := &Session{Messages: rewindHistory()}

	got := sess.TranscriptBefore(5)
	want := []TranscriptEntry{
		{Role: TranscriptUser, Content: "first"},
		{Role: TranscriptToolCall, Content: "tool call: bash"},
		{Role: TranscriptToolResult, Content: "ok"},
		{Role: TranscriptAssistant, Content: "done"},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("TranscriptBefore(5) = %+v, want %+v", got, want)
	}

	if len(sess.Messages) != len(rewindHistory()) {
		t.Fatal("TranscriptBefore changed the history")
	}
	if len(sess.TranscriptBefore(-1)) != 0 {
		t.Fatal("an index before the start shows nothing")
	}
	if !slices.Equal(sess.TranscriptBefore(99), sess.Transcript()) {
		t.Fatal("an index past the end shows the whole transcript")
	}
}

func messagesEqual(a, b Message) bool {
	return a.Role == b.Role && a.Content == b.Content && a.ToolCallID == b.ToolCallID && len(a.ToolCalls) == len(b.ToolCalls)
}

// compactedSession has five finished turns, with compaction #1 covering turns
// 1-2 and compaction #2 covering turns 1-4.
func compactedSession() *Session {
	sess := &Session{LastPromptTokens: 900}
	for _, text := range []string{"one", "two", "three", "four", "five"} {
		sess.AppendUser(text)
		sess.Messages = append(sess.Messages, Message{Role: "assistant", Content: "done " + text})
	}
	sess.AddCompaction("summary of 1-2", 2)
	sess.AddCompaction("summary of 1-4", 4)

	return sess
}

// A rewind drops the compactions covering the picked turn and keeps the older
// ones, which only summarize turns still in the history. What the model is
// sent then starts after the latest one left.
func TestRewindToDropsCompactionsCoveringTheTurn(t *testing.T) {
	cases := []struct {
		turn    int
		kept    []int // compaction numbers left
		summary string
		sent    []string // what the model is sent after the summary
	}{
		{turn: 5, kept: []int{1, 2}, summary: "summary of 1-4", sent: nil},
		{turn: 4, kept: []int{1}, summary: "summary of 1-2", sent: []string{"three", "done three"}},
		{turn: 3, kept: []int{1}, summary: "summary of 1-2", sent: nil},
		{turn: 2, kept: nil},
		{turn: 1, kept: nil},
	}

	for _, tc := range cases {
		sess := compactedSession()
		before := sess.promptChars()
		sess.RewindTo(sess.UserTurns()[tc.turn-1])

		var kept []int
		for _, c := range sess.Compactions {
			kept = append(kept, c.Number)
		}
		if !slices.Equal(kept, tc.kept) {
			t.Fatalf("rewind to %d kept compactions %v, want %v", tc.turn, kept, tc.kept)
		}
		// The measured 900 is scaled to the prompt the rewind leaves. It can
		// grow: falling back to an older summary sends more raw messages.
		if want := sess.promptChars() * 900 / before; sess.LastPromptTokens != want {
			t.Fatalf("rewind to %d: prompt estimate = %d, want %d", tc.turn, sess.LastPromptTokens, want)
		}

		if tc.kept == nil {
			if sess.IsCompacted() {
				t.Fatalf("rewind to %d left the session compacted", tc.turn)
			}
			if sess.ModelSystemPrompt() != sess.SystemPrompt {
				t.Fatalf("rewind to %d left a summary in the system prompt: %q", tc.turn, sess.ModelSystemPrompt())
			}
			if len(sess.ModelMessages()) != len(sess.Messages) {
				t.Fatalf("rewind to %d: an uncompacted session is not sent its whole history", tc.turn)
			}
			continue
		}

		if err := sess.ValidateCompaction(); err != nil {
			t.Fatalf("rewind to %d: the compaction left does not fit: %v", tc.turn, err)
		}
		var got []string
		for _, msg := range sess.ModelMessages() {
			got = append(got, msg.Content)
		}
		if !slices.Equal(got, tc.sent) {
			t.Fatalf("rewind to %d: the model is sent %q, want %q", tc.turn, got, tc.sent)
		}
		if prompt := sess.ModelSystemPrompt(); !strings.HasSuffix(prompt, "\n\n"+tc.summary) {
			t.Fatalf("rewind to %d: system prompt = %q, want it to end with %q", tc.turn, prompt, tc.summary)
		}
	}
}

// The model is sent the latest summary at the end of the system prompt, and
// only the latest; an uncompacted session's prompt is left as it is.
func TestModelSystemPromptCarriesTheLatestSummary(t *testing.T) {
	sess := &Session{SystemPrompt: "BASE"}
	if got := sess.ModelSystemPrompt(); got != "BASE" {
		t.Fatalf("uncompacted prompt = %q, want BASE", got)
	}

	sess.AppendUser("one")
	sess.AppendUser("two")
	sess.AddCompaction("FIRST", 1)
	sess.AddCompaction("SECOND", 2)

	if want := "BASE\n\n" + summaryHeading + "SECOND"; sess.ModelSystemPrompt() != want {
		t.Fatalf("prompt = %q, want %q", sess.ModelSystemPrompt(), want)
	}
	if sess.SystemPrompt != "BASE" {
		t.Fatalf("SystemPrompt changed to %q; the summary must only be added on the way out", sess.SystemPrompt)
	}

	sess.SystemPrompt = ""
	if want := summaryHeading + "SECOND"; sess.ModelSystemPrompt() != want {
		t.Fatalf("prompt without a base = %q, want %q", sess.ModelSystemPrompt(), want)
	}
}

// A rewind estimates the restored prompt from the last measured one, at the
// same tokens per character, so dropping a compaction that hid a large turn
// raises the estimate and the check before the next request can compact again.
func TestRewindEstimatesThePromptItRestores(t *testing.T) {
	build := func(measured func(chars int) int) *Session {
		sess := &Session{}
		sess.AppendUser(strings.Repeat("x", 4000)) // turn 1: large
		sess.Messages = append(sess.Messages, Message{Role: "assistant", Content: strings.Repeat("y", 100)})
		for _, text := range []string{"two", "three"} {
			sess.AppendUser(text)
			sess.Messages = append(sess.Messages, Message{Role: "assistant", Content: "done " + text})
		}
		sess.AddCompaction("s", 2)
		sess.LastPromptTokens = measured(sess.promptChars())

		return sess
	}

	// Measured at three tokens a character (a rate that divides exactly), the
	// compacted prompt is small next to the 4000-character turn it hides.
	sess := build(func(chars int) int { return chars * 3 })
	if sess.LastPromptTokens > 3*300 {
		t.Fatalf("compacted prompt measured %d tokens, want a small one", sess.LastPromptTokens)
	}

	// Rewinding to message 2 drops compaction #1 and restores turn 1 raw:
	// 4100 characters, so 12300 tokens at that rate.
	sess.RewindTo(sess.UserTurns()[1])
	if sess.IsCompacted() {
		t.Fatal("compaction #1 covers message 2 and should be dropped")
	}
	if got := sess.LastPromptTokens; got != 4100*3 {
		t.Fatalf("estimate = %d tokens, want %d", got, 4100*3)
	}

	// With nothing measured, it falls back to four characters a token.
	sess = build(func(int) int { return 0 })
	sess.RewindTo(sess.UserTurns()[1])
	if got := sess.LastPromptTokens; got != 4100/charsPerToken {
		t.Fatalf("fallback estimate = %d tokens, want %d", got, 4100/charsPerToken)
	}
}

// Compactions are numbered from 1, oldest first, and a rewind that drops the
// newest ones lets the next compaction take the next free number.
func TestCompactionNumbersContinueAfterARewind(t *testing.T) {
	sess := compactedSession()
	if latest, _ := sess.LatestCompaction(); latest.Number != 2 || latest.ThroughTurn != 4 {
		t.Fatalf("latest = %+v, want #2 through turn 4", latest)
	}

	sess.RewindTo(sess.UserTurns()[3]) // drops #2
	sess.AppendUser("four again")

	if c := sess.AddCompaction("summary of 1-3", 3); c.Number != 2 {
		t.Fatalf("next compaction = %+v, want #2", c)
	}
	if latest, _ := sess.LatestCompaction(); latest.Summary != "summary of 1-3" {
		t.Fatalf("latest = %+v, want the new #2", latest)
	}
}
