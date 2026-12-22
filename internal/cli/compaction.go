package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/shtmthw/optine/internal/harnessCore"
	"github.com/shtmthw/optine/internal/harnessSession"
)

// summarize sends the summary request. It is a variable so tests can stand in
// for the provider.
var summarize = harnessCore.Summarize

// compactionSystemPrompt replaces the session's own system prompt for the
// summary request, which would otherwise ask for tool calls or the JSON
// envelope.
const compactionSystemPrompt = `You write the compaction summary of a conversation between a user and a coding agent. Another instance of the agent will continue the work from your summary alone, without the original conversation. You cannot call tools. Reply with the summary text only.`

const compactionInstructions = `Compact the conversation above into a concise but sufficiently detailed summary. If a summary from a previous compaction is given, fold it in, so your summary covers the whole conversation.

Preserve:
- The user's primary objectives and requirements.
- Important architectural decisions and reasoning.
- Completed and unfinished work.
- Relevant technical details, files, functions and data structures.
- Constraints, invariants, and known issues.
- Failed approaches and unresolved questions.
- The immediate next steps.

Discard irrelevant conversation, repetitive explanations, and unnecessary tool output.

The summary must contain enough information for another instance of you to continue the work without access to the original conversation.

Return ONLY the compacted summary text. Do not include a preamble or commentary.`

const shortenInstructions = `Shorten the summary below to under about %d words. Keep the user's objectives, the decisions made, completed and unfinished work, key technical details and the next steps. Return ONLY the shortened summary.

%s`

// ErrNothingToCompact means the compaction was refused: everything but the
// newest message is already compacted, or there are too few messages.
var ErrNothingToCompact = errors.New("nothing new to compact")

func CompactSession(sess *harnessSession.Session, provider, model string, ctx context.Context) error {
	latest, compacted := sess.LatestCompaction()
	throughTurn := compactionCutoff(sess.TotalUserMessages, latest.ThroughTurn, sess.TurnTokens(), sess.ContextLimit)
	if throughTurn <= 0 {
		return fmt.Errorf("%w: a session needs at least two messages", ErrNothingToCompact)
	}

	// A compacted session is summarised from what the model is sent (the
	// turns after the latest cutoff) plus the latest summary.
	source, turns, previous := sess.Messages, throughTurn, ""
	if compacted {
		// Each compaction must cover more than the last, or a rewind could
		// not tell which ones still match the history.
		if throughTurn <= latest.ThroughTurn {
			return fmt.Errorf(
				"%w: messages 1-%d are already compacted (compaction #%d) and the newest message is never compacted",
				ErrNothingToCompact,
				latest.ThroughTurn,
				latest.Number,
			)
		}

		source, turns, previous = sess.ModelMessages(), throughTurn-latest.ThroughTurn, latest.Summary
	}

	toCompact, messageCompactionErr := MessageToCompact(source, turns)

	if messageCompactionErr != nil {
		return messageCompactionErr
	}

	budget, err := compactionBudgetFor(sess.ContextLimit)
	if err != nil {
		return err
	}

	result, err := summarizeTranscript(ctx, provider, model, previous, toCompact, budget)
	if err != nil {
		return err
	}

	sess.AddCompaction(shortenSummary(ctx, provider, model, result, budget), throughTurn)

	return nil
}

// keepShare is the part of the uncompacted conversation, and at most of the
// window, that a compaction keeps word for word: one fifth.
const keepShare = 5

// compactionCutoff is the last message a new compaction covers. turnTokens
// holds the size of each message after latestThrough with its run, oldest
// first. The newest message is always kept, then older ones while everything
// kept stays under a fifth of the uncompacted conversation and a fifth of the
// window. The cut goes by size, not by count, so one large run is compacted
// at once instead of being kept because it is recent. It always moves at least
// one past the latest compaction, and never covers the newest message.
func compactionCutoff(total, latestThrough int, turnTokens []int, contextLimit int) int {
	size := 0
	for _, tokens := range turnTokens {
		size += tokens
	}
	budget := size / keepShare
	if contextLimit > 0 {
		budget = min(budget, contextLimit/keepShare)
	}

	keep, kept := 0, 0
	for i := len(turnTokens) - 1; i >= 0; i-- {
		kept += turnTokens[i]
		if keep > 0 && kept > budget {
			break
		}
		keep++
	}

	return min(max(total-keep, latestThrough+1), total-1)
}

const (
	previousSummaryHeading = "Summary from the previous compaction, covering the conversation before the messages below:\n\n"
	transcriptHeading      = "The conversation to compact, oldest message first:\n\n"
	summaryLengthLine      = "\n\nKeep the summary under about %d words."
)

// compactionCharsPerToken is set below the usual 4 because code and
// non-English text take more tokens per byte.
const compactionCharsPerToken = 3

// Limits on one tool result and one tool call's arguments in a summary
// request; the saved history keeps everything.
const (
	maxTranscriptToolResult = 2000
	maxTranscriptToolArgs   = 1000
)

const minCompactionInput = 1500

// compactionBudget sizes one summary request, in bytes, so it fits the window
// with room left for the reply.
type compactionBudget struct {
	input   int // previous summary plus transcript
	summary int // most of input the previous summary may take
	entry   int // most one transcript entry may take (input - summary)
	words   int // summary length asked for
	longest int // a longer final summary is sent back to be shortened
}

// compactionBudgetFor leaves a quarter of the window (at most 8192 tokens) for
// the reply, a tenth as margin, and room for the fixed text.
func compactionBudgetFor(contextLimit int) (compactionBudget, error) {
	window := contextLimit
	if window <= 0 {
		window = harnessSession.DefaultContextLimit
	}

	reply := min(window/4, 8192)
	margin := window / 10
	fixedBytes := len(compactionSystemPrompt) + len(previousSummaryHeading) + len(transcriptHeading) + len(compactionInstructions) + len(summaryLengthLine) + 16
	fixed := fixedBytes/compactionCharsPerToken + 1

	input := (window - reply - margin - fixed) * compactionCharsPerToken
	if input < minCompactionInput {
		return compactionBudget{}, fmt.Errorf("the context window of %d tokens is too small to write a compaction summary in", window)
	}

	summary := input * 2 / 3

	return compactionBudget{
		input:   input,
		summary: summary,
		entry:   input - summary,
		words:   min(reply/2, 1500),
		longest: reply * 4,
	}, nil
}

// summarizeTranscript summarizes messages, folding in previous. A transcript
// too long for one request is split into parts, each request carrying the
// summary so far plus the next part.
func summarizeTranscript(ctx context.Context, provider, model, previous string, messages []harnessSession.Message, budget compactionBudget) (string, error) {
	summary := clip(previous, budget.summary)

	var part strings.Builder
	send := func() error {
		result, err := requestSummary(ctx, provider, model, summary, part.String(), budget.words)
		if err != nil {
			return err
		}

		summary = result
		part.Reset()

		return nil
	}

	for _, msg := range messages {
		entry := transcriptEntry(msg, budget.entry)

		if part.Len() > 0 && len(summary)+part.Len()+len(entry) > budget.input {
			if err := send(); err != nil {
				return "", err
			}
			summary = clip(summary, budget.summary)
		}

		part.WriteString(entry)
	}

	if err := send(); err != nil {
		return "", err
	}

	return summary, nil
}

// requestSummary sends one summary request, and asks again for half the words
// if the reply was cut off at the provider's length limit.
func requestSummary(ctx context.Context, provider, model, previous, transcript string, words int) (string, error) {
	result, err := summarize(ctx, provider, model, compactionSystemPrompt, compactionPrompt(previous, transcript, words))
	if errors.Is(err, harnessCore.ErrSummaryCutOff) {
		result, err = summarize(ctx, provider, model, compactionSystemPrompt, compactionPrompt(previous, transcript, words/2))
	}

	return result, err
}

// shortenSummary asks once for a shorter version of a summary longer than
// budget.longest, since it goes into every later request. It keeps the
// original if that fails or comes back no shorter.
func shortenSummary(ctx context.Context, provider, model, summary string, budget compactionBudget) string {
	if len(summary) <= budget.longest {
		return summary
	}

	shorter, err := summarize(ctx, provider, model, compactionSystemPrompt, fmt.Sprintf(shortenInstructions, budget.words, clip(summary, budget.input)))
	if err != nil || len(shorter) >= len(summary) {
		return summary
	}

	return shorter
}

func compactionPrompt(previous, transcript string, words int) string {
	var b strings.Builder

	if previous != "" {
		b.WriteString(previousSummaryHeading)
		b.WriteString(previous)
		b.WriteString("\n\n")
	}

	b.WriteString(transcriptHeading)
	b.WriteString(transcript)

	b.WriteString(compactionInstructions)
	fmt.Fprintf(&b, summaryLengthLine, words)

	return b.String()
}

// transcriptEntry renders one message as labelled plain text, at most limit
// bytes, with tool output and tool arguments cut down.
func transcriptEntry(msg harnessSession.Message, limit int) string {
	label := msg.Role
	switch {
	case msg.Role == "tool" || msg.Kind == harnessSession.KindToolResult:
		label = "tool result"
	case msg.Role == "user" && !harnessSession.IsUserTurn(msg):
		// The retry and interrupt notices and harness notes.
		label = "harness"
	}

	content, calls := strings.TrimSpace(msg.Content), msg.ToolCalls

	// An envelope reply is JSON; its tool call is shown like a native one so
	// its arguments are cut down too.
	if msg.Kind == harnessSession.KindEnvelope {
		if envelope, err := harnessSession.ParseEnvelope(content); err == nil {
			switch envelope.Type {
			case "tool_call":
				content, calls = "", []harnessSession.ToolCall{{Name: envelope.Tool, Arguments: envelope.Arguments}}
			case "final_answer":
				content = strings.TrimSpace(envelope.Content)
			}
		}
	}

	var b strings.Builder

	fmt.Fprintf(&b, "[%s]\n", label)
	if content != "" {
		if label == "tool result" {
			content = clip(content, maxTranscriptToolResult)
		}
		b.WriteString(content)
		b.WriteString("\n")
	}
	for _, call := range calls {
		arguments := []byte("{}")
		if call.Arguments != nil {
			if encoded, err := json.Marshal(call.Arguments); err == nil {
				arguments = encoded
			}
		}
		fmt.Fprintf(&b, "(tool call) %s %s\n", call.Name, clip(string(arguments), maxTranscriptToolArgs))
	}
	b.WriteString("\n")

	return clip(b.String(), limit)
}

const clipNote = "\n[... %d of %d bytes cut here for the summary request ...]\n"

// clip cuts s to at most limit bytes, keeping its start and end around a note,
// without splitting a UTF-8 character.
func clip(s string, limit int) string {
	if len(s) <= limit {
		return s
	}

	room := limit - len(fmt.Sprintf(clipNote, len(s), len(s)))
	if room <= 0 {
		return s[:runeStartAtOrBefore(s, max(limit, 0))]
	}

	head := runeStartAtOrBefore(s, room*3/5)
	tail := runeStartAtOrAfter(s, len(s)-(room-head))

	return s[:head] + fmt.Sprintf(clipNote, tail-head, len(s)) + s[tail:]
}

func runeStartAtOrBefore(s string, i int) int {
	for i > 0 && i < len(s) && !utf8.RuneStart(s[i]) {
		i--
	}

	return i
}

func runeStartAtOrAfter(s string, i int) int {
	for i < len(s) && !utf8.RuneStart(s[i]) {
		i++
	}

	return i
}

func MessageToCompact(messages []harnessSession.Message, throughTurn int) ([]harnessSession.Message, error) {
	if throughTurn <= 0 {
		return nil, fmt.Errorf("cannot compact session when the user message is either one or none")
	}

	userTurns := 0
	end := len(messages)

	for i, msg := range messages {
		if !harnessSession.IsUserTurn(msg) {
			continue
		}

		userTurns++

		// Found the first user message AFTER the requested boundary.
		if userTurns == throughTurn+1 {
			end = i
			break
		}
	}

	if userTurns < throughTurn {
		return nil, fmt.Errorf(
			"requested %d turns, but only found %d",
			throughTurn,
			userTurns,
		)
	}

	// Return a separate slice containing turns 1 through throughTurn.
	result := make([]harnessSession.Message, end)
	copy(result, messages[:end])

	return result, nil
}
