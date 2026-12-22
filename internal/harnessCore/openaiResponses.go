package harnessCore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/shtmthw/optine/internal/dataTypes"
	"github.com/shtmthw/optine/internal/harnessSession"
	"github.com/shtmthw/optine/internal/provider"
)

// OpenAI is reached through the Responses API: Chat Completions, which vLLM
// and OpenRouter imitate, refuses tools together with reasoning effort from
// GPT-5.4 on. Nothing is stored at OpenAI (store is false), so each request
// carries the conversation, with the model's encrypted reasoning.

type responsesRequest struct {
	Model        string           `json:"model"`
	Instructions string           `json:"instructions,omitempty"`
	Input        []any            `json:"input"`
	Tools        []responsesTool  `json:"tools,omitempty"`
	Reasoning    *responsesEffort `json:"reasoning,omitempty"`
	Include      []string         `json:"include,omitempty"`
	Store        bool             `json:"store"`
}

type responsesEffort struct {
	Effort string `json:"effort"`
}

type responsesTool struct {
	Type        string                         `json:"type"`
	Name        string                         `json:"name"`
	Description string                         `json:"description"`
	Parameters  dataTypes.NativeTypeParameters `json:"parameters"`
	// Strict is always sent: left out, OpenAI makes every argument required.
	Strict bool `json:"strict"`
}

type responsesMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type responsesCall struct {
	Type      string `json:"type"`
	CallID    string `json:"call_id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type responsesResult struct {
	Type   string `json:"type"`
	CallID string `json:"call_id"`
	Output string `json:"output"`
}

type responsesReply struct {
	Status string `json:"status"`
	Error  *struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
	IncompleteDetails *struct {
		Reason string `json:"reason"`
	} `json:"incomplete_details"`
	Output json.RawMessage `json:"output"`
	Usage  struct {
		InputTokens int `json:"input_tokens"`
	} `json:"usage"`
}

type responsesItem struct {
	Type    string `json:"type"`
	Phase   string `json:"phase"`
	Content []struct {
		Type    string `json:"type"`
		Text    string `json:"text"`
		Refusal string `json:"refusal"`
	} `json:"content"`
	CallID    string `json:"call_id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

func openAIResponsesChat(ctx context.Context, req hostedRequest) (hostedReply, error) {
	var response responsesReply
	if err := postJSONAuthorized(ctx, provider.OpenAIBaseURL+"/responses", req.key, responsesBody(req), &response); err != nil {
		if strings.Contains(err.Error(), "HTTP 401") {
			return hostedReply{}, fmt.Errorf("%w (%w)", ErrRejectedKey, err)
		}
		return hostedReply{}, err
	}

	return replyFromResponses(response)
}

func responsesBody(req hostedRequest) responsesRequest {
	body := responsesRequest{Model: req.model.ID, Instructions: req.system, Input: responsesInput(req.messages)}

	if req.tools {
		for _, tool := range nativeTools() {
			body.Tools = append(body.Tools, responsesTool{
				Type: "function", Name: tool.Function.Name, Description: tool.Function.Description, Parameters: tool.Function.Parameters,
			})
		}
	}
	if req.model.Reasoning {
		// Older reasoning models return it only when asked.
		body.Include = []string{"reasoning.encrypted_content"}
	}

	switch req.effort {
	case harnessSession.EffortDefault:
	case harnessSession.EffortOff:
		body.Reasoning = &responsesEffort{Effort: "none"}
	default:
		body.Reasoning = &responsesEffort{Effort: string(req.effort)}
	}

	return body
}

func responsesInput(messages []harnessSession.Message) []any {
	input := make([]any, 0, len(messages))
	var ids callIDs

	for i, msg := range messages {
		if msg.Role == "tool" {
			input = append(input, responsesResult{Type: "function_call_output", CallID: ids.result(msg.ToolCallID), Output: msg.Text()})
			continue
		}

		ids = callIDs{}
		parts, raw := rawReply(msg, "OpenAI")
		for _, part := range parts {
			input = append(input, part)
		}
		if !raw && strings.TrimSpace(msg.Text()) != "" {
			input = append(input, responsesMessage{Role: msg.Role, Content: msg.Text()})
		}
		for j, call := range msg.ToolCalls {
			id := ids.call(i, j, call.ID, raw)
			if !raw {
				input = append(input, responsesCall{Type: "function_call", CallID: id, Name: call.Name, Arguments: encodeOpenAIArguments(call.Arguments)})
			}
		}
	}

	return input
}

func replyFromResponses(response responsesReply) (hostedReply, error) {
	reply := hostedReply{promptTokens: response.Usage.InputTokens}

	switch response.Status {
	case "completed":
	case "incomplete":
		reply.stop = stopCutOff
		if d := response.IncompleteDetails; d != nil && d.Reason == "content_filter" {
			return reply, ErrRefused
		}
	default:
		if response.Error == nil {
			return reply, fmt.Errorf("OpenAI ended the reply with status %q", response.Status)
		}
		if response.Error.Code == "rate_limit_exceeded" {
			return reply, fmt.Errorf("%w: %s", ErrRateLimited, response.Error.Message)
		}
		return reply, fmt.Errorf("OpenAI could not finish the reply: %s", response.Error.Message)
	}

	var items []responsesItem
	if err := json.Unmarshal(response.Output, &items); err != nil {
		return reply, fmt.Errorf("%w: %w", ErrMalformedJSON, err)
	}

	var text, notes, refusals []string
	var calls []harnessSession.ToolCall
	for _, item := range items {
		switch item.Type {
		case "message":
			for _, part := range item.Content {
				switch {
				case part.Type == "refusal":
					refusals = append(refusals, part.Refusal)
				case part.Text == "":
				case item.Phase == "commentary":
					notes = append(notes, part.Text)
				default:
					text = append(text, part.Text)
				}
			}

		case "function_call":
			arguments, err := decodeOpenAIArguments(item.Arguments)
			if err != nil && reply.stop == stopDone {
				return reply, badToolArguments{errors.New(correctionForBadToolArguments(fmt.Errorf("tool call %q: %w", item.Name, err)))}
			}
			calls = append(calls, harnessSession.ToolCall{ID: item.CallID, Name: item.Name, Arguments: arguments})
		}
	}

	// Commentary is what the model says while it works. It is shown with the
	// tool calls it comes with, and is the answer only if there is no other.
	if len(calls) > 0 || len(text) == 0 {
		text = append(notes, text...)
	}
	if len(text) == 0 && len(calls) == 0 && len(refusals) > 0 {
		return reply, fmt.Errorf("%w: %s", ErrRefused, strings.Join(refusals, " "))
	}

	reply.message = harnessSession.Message{Role: "assistant", Content: strings.Join(text, "\n\n"), ToolCalls: calls}
	if reply.stop == stopDone {
		reply.message.Provider, reply.message.Raw = "OpenAI", response.Output
	}

	return reply, nil
}
