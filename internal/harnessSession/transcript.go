package harnessSession

import "strings"

// TranscriptRole is the display role of one previous turn.
type TranscriptRole string

const (
	TranscriptUser       TranscriptRole = "user"
	TranscriptAssistant  TranscriptRole = "assistant"
	TranscriptToolResult TranscriptRole = "tool"
	TranscriptToolCall   TranscriptRole = "tool_call"
	TranscriptEvent      TranscriptRole = "event"
)

// TranscriptEntry is one displayable message recovered from a session.
type TranscriptEntry struct {
	Role    TranscriptRole
	Content string
}

// Transcript projects stored history into user, assistant and tool messages.
func (s *Session) Transcript() []TranscriptEntry {
	if s == nil {
		return nil
	}

	return transcriptOf(s.Messages)
}

// transcriptOf shows each message by its kind. Tool calls wait in pending
// until their result arrives, so a call and its result show together.
func transcriptOf(messages []Message) []TranscriptEntry {
	entries := make([]TranscriptEntry, 0, len(messages))
	pending := make([]TranscriptEntry, 0, 4)
	pendingNames := make([]string, 0, 4)

	flushCalls := func() {
		entries = append(entries, pending...)
		pending = pending[:0]
		pendingNames = pendingNames[:0]
	}

	// popCall shows the oldest call still waiting for its result and returns
	// its tool name, "" when none waits.
	popCall := func() string {
		if len(pending) == 0 {
			return ""
		}
		entries = append(entries, pending[0])
		name := pendingNames[0]
		pending = pending[1:]
		pendingNames = pendingNames[1:]
		return name
	}

	for _, msg := range messages {
		switch {
		case msg.Kind == KindRetry:
			continue

		case msg.Kind == KindInterrupt:
			flushCalls()
			entries = append(entries, TranscriptEntry{Role: TranscriptEvent, Content: InterruptedNotice})

		case msg.Kind == KindToolResult:
			// An envelope result names its own tool.
			popCall()
			entries = append(entries, TranscriptEntry{Role: TranscriptToolResult, Content: formatToolResult(msg.Tool, msg.Content)})

		case msg.Role == "tool":
			// A native result takes the name of the call it answers.
			name := popCall()
			entries = append(entries, TranscriptEntry{Role: TranscriptToolResult, Content: formatToolResult(name, msg.Content)})

		case msg.Kind == KindNote:
			flushCalls()
			if strings.TrimSpace(msg.Content) != "" {
				entries = append(entries, TranscriptEntry{Role: TranscriptEvent, Content: msg.Content})
			}

		case msg.Kind == KindEnvelope:
			flushCalls()
			envelope, err := ParseEnvelope(msg.Content)
			switch {
			case err != nil:
				entries = append(entries, TranscriptEntry{Role: TranscriptAssistant, Content: msg.Content})
			case envelope.Type == "final_answer":
				entries = append(entries, TranscriptEntry{Role: TranscriptAssistant, Content: envelope.Content})
			default:
				pending = append(pending, TranscriptEntry{Role: TranscriptToolCall, Content: formatToolCall(envelope.Tool, envelope.Arguments)})
				pendingNames = append(pendingNames, envelope.Tool)
			}

		case len(msg.ToolCalls) > 0:
			flushCalls()
			if msg.Role == "assistant" && strings.TrimSpace(msg.Content) != "" {
				entries = append(entries, TranscriptEntry{Role: TranscriptAssistant, Content: msg.Content})
			}
			for _, tool := range msg.ToolCalls {
				pending = append(pending, TranscriptEntry{Role: TranscriptToolCall, Content: formatToolCall(tool.Name, tool.Arguments)})
				pendingNames = append(pendingNames, tool.Name)
			}

		default:
			flushCalls()
			if role, ok := transcriptRole(msg.Role, msg.Content); ok {
				entries = append(entries, TranscriptEntry{Role: role, Content: msg.Content})
			}
		}
	}

	flushCalls()

	return entries
}

func transcriptRole(role, content string) (TranscriptRole, bool) {
	if strings.TrimSpace(content) == "" {
		return "", false
	}

	switch role {
	case "user":
		return TranscriptUser, true
	case "assistant":
		return TranscriptAssistant, true
	default:
		return "", false
	}
}
