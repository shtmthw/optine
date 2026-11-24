package harnessSession

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"

	"github.com/mattthew/optine/internal/harnessPermissions"
	"github.com/mattthew/optine/internal/harnessTools"
)

// DisplayEvent is one assistant or tool message emitted during a live run.
type DisplayEvent struct {
	Role    TranscriptRole
	Content string
}

var (
	displayMu       sync.RWMutex
	displayListener func(DisplayEvent)
)

// SetDisplayEventListener registers the live TUI bridge; nil clears it.
func SetDisplayEventListener(listener func(DisplayEvent)) {
	displayMu.Lock()
	displayListener = listener
	displayMu.Unlock()
}

func emitDisplay(role TranscriptRole, content string) {
	displayMu.RLock()
	listener := displayListener
	displayMu.RUnlock()

	if listener != nil {
		listener(DisplayEvent{Role: role, Content: content})
	}
}

// NotifyAssistant emits assistant text that accompanies native tool calls.
func NotifyAssistant(content string) {
	if strings.TrimSpace(content) == "" {
		return
	}
	emitDisplay(TranscriptAssistant, content)
}

// NotifyToolCall emits the canonical tool-call line for a live run.
func NotifyToolCall(name string, arguments map[string]any) {
	emitDisplay(TranscriptToolCall, formatToolCall(name, arguments))
}

// NotifyToolResult emits the canonical tool result for a live run.
func NotifyToolResult(name, result string) {
	emitDisplay(TranscriptToolResult, formatToolResult(name, result))
}

func formatToolCall(name string, arguments map[string]any) string {
	name = strings.TrimSpace(name)
	if name == "" {
		name = "unknown"
	}
	if len(arguments) == 0 {
		return "tool call: " + name
	}

	encoded, err := json.Marshal(arguments)
	if err != nil {
		return fmt.Sprintf("tool call: %s %v", name, arguments)
	}

	return fmt.Sprintf("tool call: %s %s", name, encoded)
}

func formatToolResult(name, result string) string {
	result = strings.TrimRight(result, "\r\n")
	if strings.TrimSpace(result) == "" {
		return "(no output)"
	}

	if redacted, ok := redactSensitiveResult(name, result); ok {
		return redacted
	}

	return result
}

func redactSensitiveResult(name, result string) (string, bool) {
	inferred, path, ok := harnessTools.ResultPath(result)
	if !ok || (name != "" && name != inferred) || !harnessPermissions.IsSensitive(path) {
		return "", false
	}
	if name == "" {
		name = inferred
	}

	return fmt.Sprintf("%s %s: applied (content hidden: sensitive file)", name, path), true
}
