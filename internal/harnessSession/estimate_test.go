package harnessSession

import (
	"strings"
	"testing"
)

func appendToolBlock(s *Session, resultChars int) {
	s.Messages = append(s.Messages,
		Message{Role: "assistant", ToolCalls: []ToolCall{{ID: "call_1", Name: "bash", Arguments: map[string]any{"command": "cat big.log"}}}},
		Message{Role: "tool", ToolCallID: "call_1", Content: strings.Repeat("o", resultChars)},
	)
}

func TestEstimatePromptTokensCountsMessagesAppendedSinceTheMeasurement(t *testing.T) {
	s := &Session{SystemPrompt: "sys"}
	s.AppendUser(strings.Repeat("q", 997))

	s.RecordPromptTokens(500)
	measuredChars := s.promptChars()
	if s.lastPromptChars != measuredChars {
		t.Fatalf("lastPromptChars = %d, want the measured history's %d", s.lastPromptChars, measuredChars)
	}
	if got := s.EstimatePromptTokens(); got != 500 {
		t.Fatalf("estimate before anything is appended = %d, want the measurement, 500", got)
	}

	appendToolBlock(s, 40_000)

	want := s.promptChars() * 500 / measuredChars
	if got := s.EstimatePromptTokens(); got != want || got < 20_000 {
		t.Fatalf("estimate after a 40,000-character tool result = %d, want %d", got, want)
	}
	if s.LastPromptTokens != 500 {
		t.Fatalf("LastPromptTokens = %d; estimating must not change the measurement", s.LastPromptTokens)
	}
}

func TestRecordPromptTokensZeroKeepsThePair(t *testing.T) {
	s := &Session{SystemPrompt: "sys"}
	s.AppendUser("question")
	s.RecordPromptTokens(40)
	chars := s.lastPromptChars

	appendToolBlock(s, 400)
	s.RecordPromptTokens(0)

	if s.LastPromptTokens != 40 || s.lastPromptChars != chars {
		t.Fatalf("after RecordPromptTokens(0): tokens=%d chars=%d, want 40 and %d", s.LastPromptTokens, s.lastPromptChars, chars)
	}
}

func TestEstimatePromptTokensFallsBackWithoutAMeasurement(t *testing.T) {
	s := &Session{SystemPrompt: "sys"}
	s.AppendUser("question")
	appendToolBlock(s, 40_000)

	if got, want := s.EstimatePromptTokens(), s.promptChars()/charsPerToken; got != want {
		t.Fatalf("estimate = %d, want %d", got, want)
	}

	// What compaction does after it summarizes: the old measurement is gone.
	s.RecordPromptTokens(9000)
	s.LastPromptTokens = 0
	if got, want := s.EstimatePromptTokens(), s.promptChars()/charsPerToken; got != want {
		t.Fatalf("estimate with the measurement cleared = %d, want %d", got, want)
	}
}

func TestRewindKeepsTheEstimatePairConsistent(t *testing.T) {
	s := &Session{SystemPrompt: "sys"}
	s.AppendUser("first")
	appendToolBlock(s, 4000)
	s.AppendUser("second")
	appendToolBlock(s, 40_000)
	s.RecordPromptTokens(11_000)

	s.RewindTo(s.UserTurns()[1])

	if s.lastPromptChars != s.promptChars() {
		t.Fatalf("lastPromptChars = %d, want the rewound history's %d", s.lastPromptChars, s.promptChars())
	}
	if got := s.EstimatePromptTokens(); got != s.LastPromptTokens || got >= 11_000 {
		t.Fatalf("estimate after the rewind = %d, LastPromptTokens = %d; want equal and below 11000", got, s.LastPromptTokens)
	}
}

func TestNearlyFullAndWouldOverflowUseTheEstimate(t *testing.T) {
	// 4,000 bytes measured at 1,000 tokens: exactly 4 bytes a token.
	const base = 4000

	for _, tc := range []struct {
		addChars       int
		full, overflow bool
	}{
		{0, false, false},
		{6144*4 - base - 200, false, false},
		{6144*4 - base + 200, true, false},
		{7373*4 - base + 200, true, true},
	} {
		c := &Session{SystemPrompt: "sys", ContextLimit: 8192}
		c.AppendUser(strings.Repeat("q", base-3))
		c.RecordPromptTokens(base / 4)
		if tc.addChars > 0 {
			appendToolBlock(c, tc.addChars-len(`bash{"command":"cat big.log"}`))
		}

		full, err := c.NearlyFull()
		if err != nil || full != tc.full || c.WouldOverflow() != tc.overflow {
			t.Fatalf("+%d chars (estimate %d): NearlyFull=%v WouldOverflow=%v, want %v %v", tc.addChars, c.EstimatePromptTokens(), full, c.WouldOverflow(), tc.full, tc.overflow)
		}
	}

	if _, err := (&Session{}).NearlyFull(); err == nil {
		t.Fatal("no error for a session without a context limit")
	}
	if (&Session{}).WouldOverflow() {
		t.Fatal("a session without a context limit overflows")
	}
}

func TestRescalePromptTokensKeepsTheMeasuredRatio(t *testing.T) {
	s := &Session{SystemPrompt: "sys", ContextLimit: 8192}
	for i := 0; i < 5; i++ {
		s.AppendUser(strings.Repeat("q", 3000))
	}
	chars := s.promptChars()
	s.RecordPromptTokens(chars / 3) // a tokenizer at 3 characters a token

	s.AddCompaction("summary", 4)
	s.RescalePromptTokens()

	if want := s.promptChars() * (chars / 3) / chars; s.LastPromptTokens != want || s.lastPromptChars != s.promptChars() {
		t.Fatalf("rescaled to %d tokens for %d chars, want %d for %d", s.LastPromptTokens, s.lastPromptChars, want, s.promptChars())
	}
	if s.EstimatePromptTokens() != s.LastPromptTokens {
		t.Fatal("estimate right after rescaling differs from the rescaled size")
	}
	if fallback := s.promptChars() / charsPerToken; s.LastPromptTokens <= fallback {
		t.Fatalf("rescaled %d is not above the 4-characters fallback %d", s.LastPromptTokens, fallback)
	}
}
