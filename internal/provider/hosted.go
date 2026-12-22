package provider

import (
	"context"
	"fmt"
	"slices"
	"sync"

	"github.com/shtmthw/optine/internal/harnessPermissions"
	"github.com/shtmthw/optine/internal/harnessSession"
)

// HostedModel is what optine knows about one model of a hosted provider with
// its own API (OpenAI or Anthropic). All of them call tools natively.
type HostedModel struct {
	ID string
	// ContextLength is the most input tokens a request may have.
	ContextLength int
	// MaxOutput is the most tokens a reply may have, or 0 when unknown.
	MaxOutput int
	Effort    harnessSession.EffortSupport
	// Reasoning: the model returns reasoning that has to be sent back. For
	// Anthropic it means adaptive thinking.
	Reasoning bool
}

// HostedProviders are the providers LoadHostedModels knows, named as in
// Session.Provider. Their /connect key names are the same in lower case.
var HostedProviders = []string{"OpenAI", "Anthropic"}

var (
	hostedMu     sync.Mutex
	hostedModels = map[string][]HostedModel{}
)

// LoadHostedModels asks the provider which models apiKey can use, newest
// first, and remembers them. It also proves that the key works.
func LoadHostedModels(ctx context.Context, providerName, apiKey string) ([]HostedModel, error) {
	var (
		models []HostedModel
		err    error
	)
	switch providerName {
	case "OpenAI":
		models, err = openAIModels(ctx, apiKey)
	case "Anthropic":
		models, err = anthropicModels(ctx, apiKey)
	default:
		return nil, fmt.Errorf("unknown hosted provider %q", providerName)
	}
	if err != nil {
		return nil, err
	}
	if len(models) == 0 {
		return nil, fmt.Errorf("%s lists no models optine can use for this key", providerName)
	}

	hostedMu.Lock()
	defer hostedMu.Unlock()
	hostedModels[providerName] = models

	return slices.Clone(models), nil
}

// HostedModels returns the provider's models, loading them with the saved key
// the first time.
func HostedModels(ctx context.Context, providerName string) ([]HostedModel, error) {
	hostedMu.Lock()
	models := slices.Clone(hostedModels[providerName])
	hostedMu.Unlock()
	if len(models) > 0 {
		return models, nil
	}

	key, err := harnessPermissions.GetAPIKey(providerName)
	if err != nil {
		return nil, err
	}

	return LoadHostedModels(ctx, providerName, key)
}

// HostedModelInfo returns what is known about one model.
func HostedModelInfo(ctx context.Context, providerName, model string) (HostedModel, error) {
	models, err := HostedModels(ctx, providerName)
	if err != nil {
		return HostedModel{}, err
	}
	for _, m := range models {
		if m.ID == model {
			return m, nil
		}
	}

	return HostedModel{}, fmt.Errorf("%s does not list %s for this key", providerName, model)
}
