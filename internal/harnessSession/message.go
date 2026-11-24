package harnessSession

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// MessageKind says what a stored message is, beyond its wire role. History
// is classified when a message is added, so nothing later has to guess from
// its text.
type MessageKind string

const (
	// KindPlain is an ordinary message: a user turn for role "user", a model
	// reply, or a native tool result (role "tool").
	KindPlain MessageKind = ""
	// KindEnvelope is a model reply in the JSON envelope protocol.
	KindEnvelope MessageKind = "envelope"
	// KindToolResult is a tool result in the envelope protocol, sent to the
	// model as a user message. Tool names the tool; Content is the bare
	// result, wrapped by Text.
	KindToolResult MessageKind = "tool_result"
	// KindRetry is the harness asking the model to redo a malformed reply.
	KindRetry MessageKind = "retry"
	// KindInterrupt marks a run the user stopped.
	KindInterrupt MessageKind = "interrupt"
	// KindNote is something the harness tells the model, such as that
	// /revert put files back.
	KindNote MessageKind = "note"
)

// RetryNotice is the harness's correction after a reply it could not use.
func RetryNotice(text string) Message {
	return Message{Role: "user", Kind: KindRetry, Content: text}
}

// EnvelopeReply is a model reply in the envelope protocol, kept as sent.
func EnvelopeReply(content string) Message {
	return Message{Role: "assistant", Kind: KindEnvelope, Content: content}
}

// EnvelopeToolResult is the result of an envelope tool call.
func EnvelopeToolResult(tool, result string) Message {
	return Message{Role: "user", Kind: KindToolResult, Tool: tool, Content: result}
}

// envelopeResultFooter ends every envelope tool result the model reads.
const envelopeResultFooter = "Use this result to continue solving the user's request. " +
	"If you have enough information, return a final_answer JSON object. " +
	"If you need to run a tool, return another tool_call JSON object."

// Text is the message as the model reads it. An envelope tool result is
// stored as its bare result and wrapped here, so the wrapper has one owner.
func (m Message) Text() string {
	if m.Kind == KindToolResult {
		return fmt.Sprintf("TOOL_RESULT\ntool: %s\n\nresult:\n%s\n\n%s", m.Tool, m.Content, envelopeResultFooter)
	}

	return m.Content
}

// ParsedEnvelope is one model reply in the JSON envelope protocol: a final
// answer, or a request for one tool.
type ParsedEnvelope struct {
	Type      string
	Tool      string
	Arguments map[string]any
	Content   string
}

// ParseEnvelope reads an envelope reply, allowing markdown fences around it.
// It is the protocol's only parser: the envelope loop runs it on every reply
// and the transcript on the replies that were stored.
func ParseEnvelope(content string) (ParsedEnvelope, error) {
	var raw struct {
		Type      string          `json:"type"`
		Tool      string          `json:"tool"`
		Arguments json.RawMessage `json:"arguments"`
		Content   string          `json:"content"`
	}

	if err := json.Unmarshal([]byte(stripEnvelopeFences(content)), &raw); err != nil {
		return ParsedEnvelope{}, err
	}

	arguments, err := decodeEnvelopeArguments(raw.Arguments)
	if err != nil {
		return ParsedEnvelope{}, err
	}

	switch raw.Type {
	case "final_answer":
		if strings.TrimSpace(raw.Content) == "" {
			return ParsedEnvelope{}, errors.New("final_answer is missing content")
		}

	case "tool_call":
		if strings.TrimSpace(raw.Tool) == "" {
			return ParsedEnvelope{}, errors.New("tool_call is missing tool")
		}

	default:
		return ParsedEnvelope{}, fmt.Errorf("unsupported response type %q", raw.Type)
	}

	return ParsedEnvelope{Type: raw.Type, Tool: raw.Tool, Arguments: arguments, Content: raw.Content}, nil
}

func stripEnvelopeFences(raw string) string {
	raw = strings.TrimSpace(raw)
	raw = strings.TrimPrefix(raw, "```json")
	raw = strings.TrimPrefix(raw, "```")
	raw = strings.TrimSuffix(raw, "```")

	return strings.TrimSpace(raw)
}

// decodeEnvelopeArguments accepts an object or an OpenAI-style JSON string.
func decodeEnvelopeArguments(raw json.RawMessage) (map[string]any, error) {
	if len(raw) == 0 {
		return nil, nil
	}

	var arguments map[string]any
	if err := json.Unmarshal(raw, &arguments); err == nil {
		return arguments, nil
	}

	var encoded string
	if err := json.Unmarshal(raw, &encoded); err != nil {
		return nil, fmt.Errorf("decoding arguments %s: %w", raw, err)
	}
	if strings.TrimSpace(encoded) == "" {
		return nil, nil
	}

	if err := json.Unmarshal([]byte(encoded), &arguments); err != nil {
		return nil, fmt.Errorf("decoding arguments %q: %w", encoded, err)
	}

	return arguments, nil
}
