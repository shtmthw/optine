package harnessSession

import "strings"

// historyVersion is the stored message format. Version 2 records each
// message's Kind and keeps envelope tool results as their bare result. Files
// saved before it are classified once, on load, by the text rules below; this
// is the only place those rules live.
const historyVersion = 2

// The text the harness used for its retry corrections before messages had a
// kind.
const (
	nativeRetryPrefix   = "Your last reply wasn't usable JSON"
	envelopeRetryPrefix = "Your last reply was not a valid tool-call envelope."
	toolArgsRetryPrefix = "Your last tool call was not usable:"
)

var legacyRetryPrefixes = []string{nativeRetryPrefix, envelopeRetryPrefix, toolArgsRetryPrefix}

// classifyLegacy gives the messages of a version 1 file their kinds. A note
// such as /revert's was then an ordinary user message and counted as one in
// TotalUserMessages, so it stays one.
func classifyLegacy(messages []Message) {
	for i := range messages {
		msg := &messages[i]

		switch msg.Role {
		case "user":
			content := strings.TrimSpace(msg.Content)
			switch {
			case content == InterruptedNotice:
				msg.Kind = KindInterrupt
			case hasAnyPrefix(content, legacyRetryPrefixes):
				msg.Kind = KindRetry
			default:
				if tool, result, ok := legacyToolResult(msg.Content); ok {
					msg.Kind, msg.Tool, msg.Content = KindToolResult, tool, result
				}
			}

		case "assistant":
			if len(msg.ToolCalls) == 0 {
				if _, err := ParseEnvelope(msg.Content); err == nil {
					msg.Kind = KindEnvelope
				}
			}
		}
	}
}

func hasAnyPrefix(s string, prefixes []string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(s, p) {
			return true
		}
	}

	return false
}

// legacyToolResult reads an envelope tool result stored with its wrapper.
func legacyToolResult(raw string) (string, string, bool) {
	raw = strings.TrimSpace(raw)
	if !strings.HasPrefix(raw, "TOOL_RESULT") {
		return "", "", false
	}

	rest := strings.TrimLeft(strings.TrimPrefix(raw, "TOOL_RESULT"), "\r\n")
	if !strings.HasPrefix(rest, "tool: ") {
		return "", "", false
	}

	rest = strings.TrimPrefix(rest, "tool: ")
	lineEnd := strings.IndexByte(rest, '\n')
	if lineEnd < 0 {
		return "", "", false
	}

	tool := strings.TrimSpace(rest[:lineEnd])
	rest = strings.TrimLeft(rest[lineEnd+1:], "\r\n")

	if rest == "result:" {
		return tool, "", true
	}

	const resultPrefix = "result:\n"
	if !strings.HasPrefix(rest, resultPrefix) {
		return "", "", false
	}

	result := strings.TrimPrefix(rest, resultPrefix)
	if idx := strings.LastIndex(result, "\n\nUse this result to continue solving the user's request."); idx >= 0 {
		result = result[:idx]
	}

	return tool, result, true
}
