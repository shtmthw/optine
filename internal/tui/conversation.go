package tui

import (
	"strings"

	"github.com/mattthew/optine/internal/harnessSession"
)

// Resume display caps: the persisted history is never trimmed, only what is
// redrawn when a session is loaded or swapped.
const (
	maxResumeMessages = 200
	maxResumeBytes    = 1 << 20
)

// transcriptRoles maps saved transcript roles to display roles; entries with
// any other role are not shown.
var transcriptRoles = map[harnessSession.TranscriptRole]string{
	harnessSession.TranscriptUser:       roleUser,
	harnessSession.TranscriptAssistant:  roleAgent,
	harnessSession.TranscriptToolCall:   roleToolCall,
	harnessSession.TranscriptToolResult: roleToolResult,
	harnessSession.TranscriptEvent:      roleEvent,
}

// TranscriptMessages converts a saved transcript into the messages shown after
// a resume, mapping roles and applying the display caps.
func TranscriptMessages(entries []harnessSession.TranscriptEntry) []Message {
	messages := make([]Message, 0, len(entries))
	for _, entry := range entries {
		if role, ok := transcriptRoles[entry.Role]; ok {
			messages = append(messages, Message{Role: role, Content: entry.Content})
		}
	}

	return tailMessages(messages)
}

// CommandMessage is a slash command's grey output box, for a command whose
// AgentResult replaces the conversation and still reports what it did.
func CommandMessage(command string, lines ...string) Message {
	return Message{Role: roleCommand, Content: command + "\n" + strings.Join(lines, "\n")}
}

// tailMessages keeps the newest entries, retaining an oversized newest message.
func tailMessages(messages []Message) []Message {
	start := len(messages)
	size := 0

	for start > 0 && len(messages)-start < maxResumeMessages {
		next := size + len(messages[start-1].Content)

		if next > maxResumeBytes && start < len(messages) {
			break
		}

		size = next
		start--
	}

	return messages[start:]
}
