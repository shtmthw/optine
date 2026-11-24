package harnessCore

import (
	"context"
	"fmt"
	"strings"

	"github.com/mattthew/optine/internal/dataTypes"
	"github.com/mattthew/optine/internal/harnessPermissions"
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

	default:
		return "", fmt.Errorf("unsupported provider %q", provider)
	}

	if err != nil {
		return "", err
	}

	content = strings.TrimSpace(content)
	if content == "" {
		return "", ErrEmptyFinalAnswer
	}

	return content, nil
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

	return response.Choices[0].Message.Content, nil
}
