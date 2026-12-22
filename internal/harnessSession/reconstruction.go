package harnessSession

import (
	"encoding/json"
	"fmt"
)

// IsUserTurn reports whether msg is a message the user typed, as opposed to a
// tool result, retry correction or interrupt notice stored with role "user".
// Compaction counts turns with it so they match TotalUserMessages.
func IsUserTurn(msg Message) bool {
	return isUserTurn(msg)
}

// IsCompacted reports whether the model sees the session through a summary.
func (s *Session) IsCompacted() bool {
	return s != nil && len(s.Compactions) > 0
}

// LatestCompaction is the compaction the model's messages start after.
func (s *Session) LatestCompaction() (Compaction, bool) {
	if !s.IsCompacted() {
		return Compaction{}, false
	}

	return s.Compactions[len(s.Compactions)-1], true
}

// AddCompaction records summary, covering user turns 1 through throughTurn, as
// the session's next numbered compaction and returns it. throughTurn must be
// past the latest compaction's; CompactSession checks that before summarizing.
func (s *Session) AddCompaction(summary string, throughTurn int) Compaction {
	c := Compaction{Number: len(s.Compactions) + 1, Summary: summary, ThroughTurn: throughTurn}
	s.Compactions = append(s.Compactions, c)

	return c
}

// CompactionsKept is how many compactions survive a rewind to user turn
// number: the ones covering only turns before it. ThroughTurn grows with each
// compaction, so the survivors are always the oldest ones.
func (s *Session) CompactionsKept(number int) int {
	for i, c := range s.Compactions {
		if c.ThroughTurn >= number {
			return i
		}
	}

	return len(s.Compactions)
}

// summaryHeading introduces the latest compaction's summary at the end of the
// system prompt.
const summaryHeading = "# Earlier conversation\n\nThe start of this conversation was compacted into the summary below. The messages after this system prompt continue from where it ends.\n\n"

// ModelSystemPrompt is the system prompt the model is sent: SystemPrompt,
// followed by the latest compaction's summary when the session is compacted.
// The summary goes here rather than into the messages so the conversation
// still opens with a user message, which some chat templates require.
func (s *Session) ModelSystemPrompt() string {
	latest, ok := s.LatestCompaction()
	if !ok {
		return s.SystemPrompt
	}

	if s.SystemPrompt == "" {
		return summaryHeading + latest.Summary
	}

	return s.SystemPrompt + "\n\n" + summaryHeading + latest.Summary
}

// turnStart returns the index in Messages of user turn number, or
// len(Messages) when there is no such turn, and how many user turns come
// before that index.
func (s *Session) turnStart(number int) (int, int) {
	turns := 0
	for i, msg := range s.Messages {
		if !isUserTurn(msg) {
			continue
		}

		turns++
		if turns == number {
			return i, turns - 1
		}
	}

	return len(s.Messages), turns
}

// ModelMessages is the part of the history the model is sent: every message
// after the turns the latest compaction covers (its summary goes in
// ModelSystemPrompt), or the whole history when nothing is compacted. It is
// cut from Messages on every call, so there is no second copy to keep in
// step; callers only read it.
func (s *Session) ModelMessages() []Message {
	latest, ok := s.LatestCompaction()
	if !ok {
		return s.Messages
	}

	start, _ := s.turnStart(latest.ThroughTurn + 1)

	return s.Messages[start:]
}

// ValidateCompaction reports whether the latest compaction fits the history:
// it has a summary, and the history still holds every turn it covers. A
// session that fails it is refused rather than sent half a conversation.
func (s *Session) ValidateCompaction() error {
	latest, ok := s.LatestCompaction()
	if !ok {
		return nil
	}

	if latest.Summary == "" {
		return fmt.Errorf("invalid compaction #%d: it has no summary", latest.Number)
	}
	if latest.ThroughTurn <= 0 {
		return fmt.Errorf("invalid compaction #%d: throughTurn must be greater than zero", latest.Number)
	}
	if _, userTurns := s.turnStart(latest.ThroughTurn + 1); userTurns < latest.ThroughTurn {
		return fmt.Errorf(
			"compaction #%d covers turn %d, but session only contains %d user turns",
			latest.Number,
			latest.ThroughTurn,
			userTurns,
		)
	}

	return nil
}

// charsPerToken is the rough estimate used when no prompt was measured.
const charsPerToken = 4

// promptChars is the size, in characters, of what the model is sent for this
// session: the system prompt with any summary, and the messages after the
// latest compaction.
func (s *Session) promptChars() int {
	n := len(s.ModelSystemPrompt())
	for _, msg := range s.ModelMessages() {
		n += messageChars(msg)
	}

	return n
}

// messageChars is the size of one message as the model is sent it.
func messageChars(msg Message) int {
	n := len(msg.Text())
	for _, call := range msg.ToolCalls {
		n += len(call.Name)
		if arguments, err := json.Marshal(call.Arguments); err == nil {
			n += len(arguments)
		}
	}

	return n
}

// TurnTokens estimates the size of each user turn the latest compaction does
// not cover, oldest first: the message and everything its run added. It uses
// the same measured ratio as EstimatePromptTokens.
func (s *Session) TurnTokens() []int {
	var turns []int
	for _, msg := range s.ModelMessages() {
		if isUserTurn(msg) {
			turns = append(turns, 0)
		}
		if len(turns) > 0 {
			turns[len(turns)-1] += messageChars(msg)
		}
	}
	for i, chars := range turns {
		turns[i] = estimatePromptTokens(chars, s.LastPromptTokens, s.lastPromptChars)
	}

	return turns
}

// NearlyFull reports whether the next request would take three quarters of
// the window. Every automatic compaction starts from this check.
func (s *Session) NearlyFull() (bool, error) {
	if s.ContextLimit <= 0 {
		return false, fmt.Errorf("invalid context limit: %d", s.ContextLimit)
	}

	return s.EstimatePromptTokens() >= s.ContextLimit-s.ContextLimit/4, nil
}

// WouldOverflow reports whether the next request would leave under a tenth of
// the window for the reply.
func (s *Session) WouldOverflow() bool {
	return s.ContextLimit > 0 && s.EstimatePromptTokens() >= s.ContextLimit-s.ContextLimit/10
}

// RescalePromptTokens re-estimates LastPromptTokens at the measured ratio
// after the history changed without a request, such as by compaction.
func (s *Session) RescalePromptTokens() {
	s.LastPromptTokens = s.EstimatePromptTokens()
	s.lastPromptChars = s.promptChars()
}

// EstimatePromptTokens estimates the next request's size: the last measurement
// scaled to what is sent now, so messages appended since it count. With
// nothing measured it falls back to charsPerToken.
func (s *Session) EstimatePromptTokens() int {
	return estimatePromptTokens(s.promptChars(), s.LastPromptTokens, s.lastPromptChars)
}

// estimatePromptTokens estimates a prompt of chars characters at the tokens
// per character of the last measured prompt (measuredTokens for measuredChars
// characters), so it matches the model's tokenizer and the kind of text in the
// session. With nothing measured it falls back to charsPerToken.
func estimatePromptTokens(chars, measuredTokens, measuredChars int) int {
	if measuredTokens > 0 && measuredChars > 0 {
		return int(int64(chars) * int64(measuredTokens) / int64(measuredChars))
	}

	return chars / charsPerToken
}
