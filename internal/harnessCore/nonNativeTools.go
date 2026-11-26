package harnessCore

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"log"
	"strings"

	"github.com/mattthew/optine/internal/dataTypes"
	"github.com/mattthew/optine/internal/harnessPermissions"
	"github.com/mattthew/optine/internal/harnessSession"
)

func nonNativeWireMessage(msg harnessSession.Message) *dataTypes.NonNativeMessage {
	role := msg.Role
	if role == "tool" {
		role = "user"
	}

	return &dataTypes.NonNativeMessage{Role: role, Content: msg.Text()}
}

func produceNonNativeReqBody(messages []harnessSession.Message, modelName string, systemPrompt string, effort effortWire) dataTypes.NonNativeChatRequest {

	allMessages := make([]*dataTypes.NonNativeMessage, 0, len(messages)+1)
	if systemPrompt != "" {
		allMessages = append(allMessages, &dataTypes.NonNativeMessage{Role: "system", Content: systemPrompt})
	}
	for _, msg := range messages {
		allMessages = append(allMessages, nonNativeWireMessage(msg))
	}

	var requestBody = dataTypes.NonNativeChatRequest{
		Model:    modelName,
		Messages: allMessages,
		Stream:   false,

		// Valid JSON output, not native tool calling.
		Format: "json",
		Think:  effort.Think,
	}

	return requestBody
}

func produceOpenAINonNativeReqBody(messages []harnessSession.Message, modelName string, systemPrompt string, effort effortWire) dataTypes.OpenAINonNativeChatRequest {

	var responseFormat = dataTypes.NonNativeResponseFormat{
		Type: "json_object",
	}

	allMessages := make([]*dataTypes.NonNativeMessage, 0, len(messages)+1)
	if systemPrompt != "" {
		allMessages = append(allMessages, &dataTypes.NonNativeMessage{Role: "system", Content: systemPrompt})
	}
	for _, msg := range messages {
		allMessages = append(allMessages, nonNativeWireMessage(msg))
	}

	var requestBody = dataTypes.OpenAINonNativeChatRequest{
		Model:    modelName,
		Messages: allMessages,
		Stream:   false,

		// vLLM and OpenRouter spell Ollama's Format:"json" as response_format.
		ResponseFormat: &responseFormat,

		Reasoning:       effort.Reasoning,
		ReasoningEffort: effort.ReasoningEffort,
	}

	return requestBody
}

func ollamaNonNativeChat(ctx context.Context, messages []harnessSession.Message, modelName string, systemPrompt string, _, _ string, effort effortWire) (*dataTypes.NonNativeMessage, int, error) {

	var result dataTypes.NonNativeChatResponse

	if err := postJSON(ctx, ollamaChatURL, produceNonNativeReqBody(messages, modelName, systemPrompt, effort), &result); err != nil {
		return nil, 0, err
	}

	return &result.Message, result.PromptEvalCount, nil
}

func openAiNonNativeChat(ctx context.Context, messages []harnessSession.Message, modelName string, systemPrompt string, chatURL string, apiKey string, effort effortWire) (*dataTypes.NonNativeMessage, int, error) {

	var result dataTypes.OpenAINonNativeChatResponse

	if err := postJSONAuthorized(ctx, chatURL, apiKey, produceOpenAINonNativeReqBody(messages, modelName, systemPrompt, effort), &result); err != nil {
		return nil, 0, err
	}

	if len(result.Choices) == 0 {
		return nil, 0, ErrNoChoices
	}

	return &result.Choices[0].Message, result.Usage.PromptTokens, nil
}

// maxEnvelopeExcerpt caps the raw reply quoted in a correction.
const maxEnvelopeExcerpt = 500

// correctionForBadEnvelope builds the retry instruction for a malformed reply.
func correctionForBadEnvelope(raw string) string {
	if runes := []rune(raw); len(runes) > maxEnvelopeExcerpt {
		raw = string(runes[:maxEnvelopeExcerpt])
	}
	return fmt.Sprintf(
		"Your last reply was not a valid tool-call envelope. Reply with exactly one valid JSON object and nothing else, no markdown fences. What you sent was:\n%s",
		strings.TrimSpace(raw),
	)
}

type nonNativeChat func(ctx context.Context, messages []harnessSession.Message, modelName, systemPrompt, chatURL, apiKey string, effort effortWire) (*dataTypes.NonNativeMessage, int, error)

// NonNativeAgentCall runs the envelope loop without mid-run compaction.
func NonNativeAgentCall(ctx context.Context, sess *harnessSession.Session, reader *bufio.Reader, provider string, modelName string) (string, error) {
	return nonNativeAgentCall(ctx, sess, reader, provider, modelName, nil)
}

// nonNativeAgentCall is the envelope loop. Each request is cut from the
// session's one history, so a compaction in the middle of the run applies to
// the next request by itself.
func nonNativeAgentCall(ctx context.Context, sess *harnessSession.Session, reader *bufio.Reader, provider string, modelName string, compact CompactFunc) (string, error) {

	var chat nonNativeChat
	var chatURL, apiKey string

	switch provider {

	case "Ollama":
		chat = ollamaNonNativeChat

	case "vLLM":
		chat, chatURL = openAiNonNativeChat, vLLMChatURL

	case "Openrouter":
		key, err := harnessPermissions.GetAPIKey("openrouter")
		if err != nil {
			return "", err
		}
		chat, chatURL, apiKey = openAiNonNativeChat, openRouterChatURL, key

	default:
		return "", fmt.Errorf("unsupported provider %q", provider)
	}

	effort := wireEffort(provider, sess.EffortSupport, sess.Effort)

	turns := baseTurns
	badBodies := 0
	fit := newContextFitter(sess, compact)
	for turn := 0; turn < turns; turn++ {
		if err := fit.beforeRequest(); err != nil {
			return "", err
		}

		reply, promptTokens, err := chat(ctx, sess.ModelMessages(), modelName, sess.ModelSystemPrompt(), chatURL, apiKey, effort)
		if err != nil {
			if errors.Is(err, ErrMalformedJSON) {
				correction, abort := handleMalformedBody(&badBodies, fmt.Errorf("malformed HTTP body from %s: %w", provider, err))
				if abort != nil {
					return "", abort
				}
				turns = extendTurns(turns)
				log.Printf("non-native turn %d: malformed body (%d/%d), asking model to re-issue", turn+1, badBodies, maxBadBodies)
				sess.Messages = append(sess.Messages, harnessSession.RetryNotice(correction))
				continue
			}
			if retry, end := fit.tooLong(err); retry {
				turns = extendTurns(turns)
				log.Printf("non-native turn %d: the request was too long for the context window; sending it again shrunk", turn+1)
				continue
			} else if end != nil {
				return "", end
			}
			return "", err
		}
		sess.RecordPromptTokens(promptTokens)

		envelope, err := harnessSession.ParseEnvelope(reply.Content)
		if err != nil {
			_, abort := handleMalformedBody(&badBodies, fmt.Errorf("invalid JSON response from %s: %w", provider, err))
			if abort != nil {
				return "", abort
			}
			turns = extendTurns(turns)
			log.Printf("non-native turn %d: malformed envelope (%d/%d), asking model to re-issue", turn, badBodies, maxBadBodies)
			sess.Messages = append(sess.Messages, harnessSession.RetryNotice(correctionForBadEnvelope(reply.Content)))
			continue
		}
		badBodies = 0

		switch envelope.Type {
		case "final_answer":
			// Keep the assistant envelope in the transcript.
			sess.Messages = append(sess.Messages, harnessSession.EnvelopeReply(reply.Content))

			return envelope.Content, nil

		case "tool_call":
			result := runTool(ctx, reader, envelope.Tool, envelope.Arguments)
			result = limitToolResults(sess, []harnessSession.ToolCall{{Name: envelope.Tool, Arguments: envelope.Arguments}}, []string{result})[0]

			// Keep the request and result together. The envelope protocol has
			// no tool role, so the result goes back as a user message.
			sess.Messages = append(sess.Messages,
				harnessSession.EnvelopeReply(reply.Content),
				harnessSession.EnvelopeToolResult(envelope.Tool, result),
			)

			turns = extendTurns(turns)

		default:
			return "", fmt.Errorf(
				"unknown response type %q",
				envelope.Type,
			)
		}
	}

	return "", ErrMaxInferenceCalls
}
