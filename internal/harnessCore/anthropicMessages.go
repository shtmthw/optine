package harnessCore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/packages/param"

	"github.com/shtmthw/optine/internal/harnessSession"
	"github.com/shtmthw/optine/internal/provider"
)

// defaultAnthropicOutput is the output limit for a model that reports none.
const defaultAnthropicOutput = 32_000

// anthropicChat sends one request to the Messages API. It streams, which the
// API needs for long replies, and returns the reply when it is complete.
func anthropicChat(ctx context.Context, req hostedRequest) (hostedReply, error) {
	client := provider.AnthropicClient(req.key)

	stream := client.Beta.Messages.NewStreaming(ctx, anthropicParams(req))
	defer stream.Close()

	var message anthropic.BetaMessage
	for stream.Next() {
		if err := message.Accumulate(stream.Current()); err != nil {
			return hostedReply{}, fmt.Errorf("%w: %w", ErrMalformedJSON, err)
		}
	}
	if err := stream.Err(); err != nil {
		return hostedReply{}, anthropicError(err)
	}

	return replyFromAnthropic(message)
}

func anthropicParams(req hostedRequest) anthropic.BetaMessageNewParams {
	maxTokens := req.model.MaxOutput
	if maxTokens <= 0 {
		maxTokens = defaultAnthropicOutput
	}

	thinks := req.model.Reasoning && req.effort != harnessSession.EffortOff
	params := anthropic.BetaMessageNewParams{
		Model:     anthropic.Model(req.model.ID),
		MaxTokens: int64(maxTokens),
		Messages:  anthropicHistory(req.messages, thinks),
		// Every request repeats the conversation, so without the cache each
		// turn would pay for all of it again.
		CacheControl: anthropic.NewBetaCacheControlEphemeralParam(),
	}
	if req.system != "" {
		params.System = []anthropic.BetaTextBlockParam{{Text: req.system}}
	}

	if req.tools {
		for _, tool := range nativeTools() {
			params.Tools = append(params.Tools, anthropic.BetaToolUnionParam{OfTool: &anthropic.BetaToolParam{
				Name:        tool.Function.Name,
				Description: anthropic.String(tool.Function.Description),
				InputSchema: anthropic.BetaToolInputSchemaParam{
					Properties: tool.Function.Parameters.Properties,
					Required:   tool.Function.Parameters.Required,
				},
			}})
		}
	}

	switch {
	case thinks:
		// Thinking is signed for the exact conversation it came from, and
		// newer models answer 400 when anything before it has changed.
		// Compaction, a cleared tool result and an updated system prompt all
		// change it, so ask for the thinking they outdate to be dropped.
		params.Thinking = anthropic.BetaThinkingConfigParamUnion{OfAdaptive: &anthropic.BetaThinkingConfigAdaptiveParam{
			BlockBinding: anthropic.BetaThinkingBlockBindingParam{
				PrefixMismatchBehavior: anthropic.BetaThinkingPrefixMismatchBehaviorDropBlock,
			},
		}}
		params.Betas = []anthropic.AnthropicBeta{anthropic.AnthropicBetaThinkingBindingControls2026_08_01}
	case req.model.Reasoning:
		params.Thinking = anthropic.BetaThinkingConfigParamUnion{OfDisabled: &anthropic.BetaThinkingConfigDisabledParam{}}
	}
	if req.effort != harnessSession.EffortDefault && req.effort != harnessSession.EffortOff {
		params.OutputConfig = anthropic.BetaOutputConfigParam{Effort: anthropic.BetaOutputConfigEffort(req.effort)}
	}

	return params
}

// anthropicHistory turns the history into alternating user and assistant
// messages. All results of one reply's tool calls go into the one user
// message after it, which the API requires, with any notice that follows.
func anthropicHistory(messages []harnessSession.Message, thinks bool) []anthropic.BetaMessageParam {
	var (
		history []anthropic.BetaMessageParam
		user    []anthropic.BetaContentBlockParamUnion
		ids     callIDs
	)
	flush := func() {
		if len(user) > 0 {
			history = append(history, anthropic.NewBetaUserMessage(user...))
			user = nil
		}
	}

	for i, msg := range messages {
		text := msg.Text()

		switch msg.Role {
		case "tool":
			if strings.TrimSpace(text) == "" { // the API refuses an empty text block
				text = "(no output)"
			}
			user = append(user, anthropic.NewBetaToolResultBlock(ids.result(msg.ToolCallID), text, false))
			continue
		case "user":
			if strings.TrimSpace(text) != "" {
				user = append(user, anthropic.NewBetaTextBlock(text))
			}
			continue
		}

		parts, raw := rawReply(msg, "Anthropic")
		if raw && !thinks {
			parts = withoutThinking(parts)
		}

		var blocks []anthropic.BetaContentBlockParamUnion
		for _, part := range parts {
			blocks = append(blocks, param.Override[anthropic.BetaContentBlockParamUnion](part))
		}
		if !raw && strings.TrimSpace(text) != "" {
			blocks = append(blocks, anthropic.NewBetaTextBlock(text))
		}

		ids = callIDs{}
		for j, call := range msg.ToolCalls {
			id := ids.call(i, j, call.ID, raw)
			if !raw {
				arguments := call.Arguments
				if arguments == nil {
					arguments = map[string]any{}
				}
				blocks = append(blocks, anthropic.NewBetaToolUseBlock(id, arguments, call.Name))
			}
		}
		if len(blocks) == 0 {
			continue
		}

		flush()
		history = append(history, anthropic.BetaMessageParam{OfAssistant: &anthropic.BetaAssistantMessageParam{Content: blocks}})
	}
	flush()

	return history
}

// withoutThinking drops the thinking from a reply, for requests with thinking
// turned off: they cannot ask for outdated thinking to be ignored.
func withoutThinking(parts []json.RawMessage) []json.RawMessage {
	var kept []json.RawMessage
	for _, part := range parts {
		var block struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(part, &block) == nil && (block.Type == "thinking" || block.Type == "redacted_thinking") {
			continue
		}
		kept = append(kept, part)
	}

	return kept
}

func replyFromAnthropic(message anthropic.BetaMessage) (hostedReply, error) {
	usage := message.Usage
	reply := hostedReply{promptTokens: int(usage.InputTokens + usage.CacheCreationInputTokens + usage.CacheReadInputTokens)}

	switch message.StopReason {
	case anthropic.BetaStopReasonMaxTokens:
		reply.stop = stopCutOff
	case anthropic.BetaStopReasonModelContextWindowExceeded:
		reply.stop = stopWindowEnd
	case anthropic.BetaStopReasonRefusal:
		if why := message.StopDetails.Explanation; why != "" {
			return reply, fmt.Errorf("%w: %s", ErrRefused, why)
		}
		return reply, ErrRefused
	}

	var text []string
	var calls []harnessSession.ToolCall
	for _, block := range message.Content {
		switch b := block.AsAny().(type) {
		case anthropic.BetaTextBlock:
			if b.Text != "" {
				text = append(text, b.Text)
			}

		case anthropic.BetaToolUseBlock:
			var arguments map[string]any
			if raw := b.JSON.Input.Raw(); raw != "" {
				if err := json.Unmarshal([]byte(raw), &arguments); err != nil && reply.stop == stopDone {
					return reply, badToolArguments{errors.New(correctionForBadToolArguments(fmt.Errorf("tool call %q: %w", b.Name, err)))}
				}
			}
			calls = append(calls, harnessSession.ToolCall{ID: b.ID, Name: b.Name, Arguments: arguments})
		}
	}

	reply.message = harnessSession.Message{Role: "assistant", Content: strings.Join(text, "\n\n"), ToolCalls: calls}
	if reply.stop == stopDone {
		raw, err := json.Marshal(message.ToParam().OfAssistant.Content)
		if err != nil {
			return reply, fmt.Errorf("keeping the reply: %w", err)
		}
		reply.message.Provider, reply.message.Raw = "Anthropic", raw
	}

	return reply, nil
}

// anthropicError maps the SDK's errors, which it has already retried where
// that can help, onto the ones the loops know.
func anthropicError(err error) error {
	var apiErr *anthropic.Error
	if !errors.As(err, &apiErr) {
		return fmt.Errorf("calling Anthropic: %w", err)
	}

	detail := apiErr.Message
	if detail == "" {
		detail = http.StatusText(apiErr.StatusCode)
	}

	switch {
	case apiErr.StatusCode == http.StatusUnauthorized:
		return fmt.Errorf("%w (%s)", ErrRejectedKey, detail)
	case apiErr.StatusCode == http.StatusTooManyRequests:
		return fmt.Errorf("%w: %s", ErrRateLimited, detail)
	case isContextLengthError(apiErr.StatusCode, detail):
		return fmt.Errorf("%w: Anthropic returned HTTP %d: %s", ErrContextLength, apiErr.StatusCode, detail)
	}

	return fmt.Errorf("Anthropic returned HTTP %d: %s", apiErr.StatusCode, detail)
}
