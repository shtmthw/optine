package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/mattthew/optine/internal/harnessCore"
	"github.com/mattthew/optine/internal/harnessSession"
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

func CompactSession(sess *harnessSession.Session, provider, model string, ctx context.Context) error {
	// latest is the zero Compaction, covering no messages, when the session
	// has not been compacted yet.
	latest, compacted := sess.LatestCompaction()
	throughTurn := compactionCutoff(sess.TotalUserMessages, latest.ThroughTurn)

	// An already compacted session is summarised from what the model is sent
	// (the turns after the latest cutoff) plus the latest summary, so the
	// input still fits the context window. Those messages count user turns
	// from the latest cutoff onward.
	source, turns, previous := sess.Messages, throughTurn, ""
	if compacted {
		// Each compaction must cover more than the one before it, or a rewind
		// could no longer tell which ones still match the history. The cutoff
		// only fails to move past the latest when every message but the
		// newest is already compacted. MessageToCompact's own error is about
		// a session with too few messages, which is not what happened here.
		if throughTurn <= latest.ThroughTurn {
			return fmt.Errorf(
				"nothing new to compact: messages 1-%d are already compacted (compaction #%d) and the newest message is never compacted",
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

	// The conversation goes in as one plain-text message rather than as the
	// original messages, so the request carries no tool calls or tool results
	// and needs no tools advertised.
	result, err := summarize(ctx, provider, model, compactionSystemPrompt, compactionPrompt(previous, toCompact))
	if err != nil {
		return err
	}

	sess.AddCompaction(result, throughTurn)

	return nil
}

// compactionCutoff is the last message a new compaction covers, given the
// session's message count and the last message the latest compaction covers
// (0 if none): the oldest 80% of the messages, but at least one message past
// the latest compaction, and never the newest message. A result of 0 or less
// means there is nothing to compact yet.
//
// The 80% alone moves only four times every five messages, and the
// compaction before a message sees the same count as the mid-run compaction
// of the run before it, so on its own it often lands on the latest cutoff
// while older messages are still uncompacted. With nothing compacted yet the
// result is the plain 80%.
func compactionCutoff(total, latestThrough int) int {
	return min(max(total*80/100, latestThrough+1), total-1)
}

// compactionPrompt writes the summary request: the previous compaction's
// summary if there is one, then messages as a plain-text transcript, then the
// instructions.
func compactionPrompt(previous string, messages []harnessSession.Message) string {
	var b strings.Builder

	if previous != "" {
		b.WriteString("Summary from the previous compaction, covering the conversation before the messages below:\n\n")
		b.WriteString(previous)
		b.WriteString("\n\n")
	}

	b.WriteString("The conversation to compact, oldest message first:\n\n")
	for _, msg := range messages {
		writeTranscriptMessage(&b, msg)
	}

	b.WriteString(compactionInstructions)

	return b.String()
}

// writeTranscriptMessage writes one message of the compaction transcript under
// a label saying who it is from.
func writeTranscriptMessage(b *strings.Builder, msg harnessSession.Message) {
	label := msg.Role
	switch {
	case msg.Role == "tool" || msg.Kind == harnessSession.KindToolResult:
		label = "tool result"
	case msg.Role == "user" && !harnessSession.IsUserTurn(msg):
		// The retry and interrupt notices and harness notes.
		label = "harness"
	}

	fmt.Fprintf(b, "[%s]\n", label)
	if content := strings.TrimSpace(msg.Content); content != "" {
		b.WriteString(content)
		b.WriteString("\n")
	}
	for _, call := range msg.ToolCalls {
		arguments := []byte("{}")
		if call.Arguments != nil {
			if encoded, err := json.Marshal(call.Arguments); err == nil {
				arguments = encoded
			}
		}
		fmt.Fprintf(b, "(tool call) %s %s\n", call.Name, arguments)
	}
	b.WriteString("\n")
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
