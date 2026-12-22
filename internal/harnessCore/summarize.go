package harnessCore

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/shtmthw/optine/internal/dataTypes"
	"github.com/shtmthw/optine/internal/harnessPermissions"
)

// Summarize sends one plain chat request, systemPrompt and then prompt as the
// only user message, and returns the reply's text. It advertises no tools and
// asks for no JSON format, so compaction's summary run can never call a tool
// and works the same in both tool-calling modes.
func Summarize(ctx context.Context, provider, modelName, systemPrompt, prompt string) (string, error) {
	var (
		content string
		err     error
	)

	switch provider {
	case "Ollama":
		content, err = summarizeOllama(ctx, modelName, systemPrompt, prompt)

	case "vLLM":
		content, err = summarizeOpenAI(ctx, vLLMChatURL, "", modelName, systemPrompt, prompt)

	case "Openrouter":
		key, keyErr := harnessPermissions.GetAPIKey("openrouter")
		if keyErr != nil {
			return "", keyErr
		}
		content, err = summarizeOpenAI(ctx, openRouterChatURL, key, modelName, systemPrompt, prompt)

	case "OpenAI", "Anthropic":
		content, err = summarizeHosted(ctx, provider, modelName, systemPrompt, prompt)

	default:
		return "", fmt.Errorf("unsupported provider %q", provider)
	}

	if err != nil {
		return "", err
	}

	content = stripThinking(strings.TrimSpace(content))
	if content == "" {
		return "", ErrEmptyFinalAnswer
	}

	return content, nil
}

// ErrSummaryCutOff means the summary stopped at the provider's length limit.
var ErrSummaryCutOff = errors.New("the summary was cut off at the provider's length limit")

// stripThinking drops a leading <think>…</think> block, which reasoning models
// served without a reasoning parser put in the reply. An unclosed block is all
// reasoning, so nothing is left.
func stripThinking(content string) string {
	rest, ok := strings.CutPrefix(content, "<think>")
	if !ok {
		return content
	}

	_, answer, closed := strings.Cut(rest, "</think>")
	if !closed {
		return ""
	}

	return strings.TrimSpace(answer)
}

func summarizeOllama(ctx context.Context, modelName, systemPrompt, prompt string) (string, error) {
	body := dataTypes.NativeToolChatRequest{
		Model: modelName,
		Messages: []*dataTypes.NativeTooltypeMessage{
			{Role: "system", Content: systemPrompt},
			{Role: "user", Content: prompt},
		},
		Stream: false,
	}

	var response dataTypes.NativeToolChatResponse
	if err := postJSON(ctx, ollamaChatURL, body, &response); err != nil {
		return "", err
	}
	if response.DoneReason == "length" {
		return "", ErrSummaryCutOff
	}

	return response.Message.Content, nil
}

// summarizeOpenAI serves vLLM and OpenRouter, which share the OpenAI shape.
func summarizeOpenAI(ctx context.Context, chatURL, apiKey, modelName, systemPrompt, prompt string) (string, error) {
	body := dataTypes.OpenAIChatRequest{
		Model: modelName,
		Messages: []*dataTypes.OpenAIChatMessage{
			{Role: "system", Content: systemPrompt},
			{Role: "user", Content: prompt},
		},
		Stream: false,
	}

	var response dataTypes.OpenAIChatResponse
	if err := postJSONAuthorized(ctx, chatURL, apiKey, body, &response); err != nil {
		return "", err
	}

	if len(response.Choices) == 0 {
		return "", ErrNoChoices
	}
	if response.Choices[0].FinishReason == "length" {
		return "", ErrSummaryCutOff
	}

	return response.Choices[0].Message.Content, nil
}
