package provider

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"

	"github.com/shtmthw/optine/internal/harnessSession"
)

// AnthropicBaseURL replaces Anthropic's API address in tests.
var AnthropicBaseURL string

// AnthropicClient talks to Anthropic with the key saved by /connect. The
// environment's ANTHROPIC_* variables are ignored, so a conversation never
// goes to another account or address than the one the user picked.
func AnthropicClient(apiKey string) anthropic.Client {
	opts := []option.RequestOption{option.WithoutEnvironmentDefaults(), option.WithAPIKey(apiKey)}
	if AnthropicBaseURL != "" {
		opts = append(opts, option.WithBaseURL(AnthropicBaseURL))
	}

	return anthropic.NewClient(opts...)
}

func anthropicModels(ctx context.Context, apiKey string) ([]HostedModel, error) {
	client := AnthropicClient(apiKey)

	// The API lists the newest first.
	var models []HostedModel
	pages := client.Models.ListAutoPaging(ctx, anthropic.ModelListParams{})
	for pages.Next() {
		info := pages.Current()
		if info.Lifecycle == anthropic.ModelInfoLifecycleRetired {
			continue
		}
		models = append(models, anthropicModel(info))
	}

	if err := pages.Err(); err != nil {
		var apiErr *anthropic.Error
		if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusUnauthorized {
			return nil, errors.New("invalid Anthropic API key")
		}
		return nil, fmt.Errorf("listing Anthropic's models: %w", err)
	}

	return models, nil
}

func anthropicModel(info anthropic.ModelInfo) HostedModel {
	var levels []harnessSession.Effort
	if effort := info.Capabilities.Effort; effort.Supported {
		for _, l := range []struct {
			ok    bool
			level harnessSession.Effort
		}{
			{effort.Low.Supported, harnessSession.EffortLow},
			{effort.Medium.Supported, harnessSession.EffortMedium},
			{effort.High.Supported, harnessSession.EffortHigh},
			{effort.Xhigh.Supported, harnessSession.EffortXHigh},
			{effort.Max.Supported, harnessSession.EffortMax},
		} {
			if l.ok {
				levels = append(levels, l.level)
			}
		}
	}

	thinking := info.Capabilities.Thinking
	if thinking.Types.Adaptive.Supported && thinking.Types.Disabled.Supported {
		levels = append(levels, harnessSession.EffortOff)
	}

	return HostedModel{
		ID:            info.ID,
		ContextLength: int(info.MaxInputTokens),
		MaxOutput:     int(info.MaxTokens),
		Effort:        harnessSession.NewEffortSupport(levels, harnessSession.EffortDefault),
		Reasoning:     thinking.Types.Adaptive.Supported,
	}
}
