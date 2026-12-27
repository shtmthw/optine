package provider

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/shtmthw/optine/internal/dataTypes"
)

var AllOpenrouterModels []dataTypes.OpenRouterModel
var globalRemoteClient = &http.Client{
	Timeout: 25 * time.Second,
}

// ValidateOpenRouterKey proves that the key works, loads the catalog, and
// returns the model /remote starts on.
func ValidateOpenRouterKey(apiKey string) (dataTypes.OpenRouterModel, error) {
	req, err := http.NewRequest(
		http.MethodGet,
		"https://openrouter.ai/api/v1/key",
		nil,
	)
	if err != nil {
		return dataTypes.OpenRouterModel{}, err
	}

	req.Header.Set("Authorization", "Bearer "+apiKey)

	resp, err := globalRemoteClient.Do(req)
	if err != nil {
		return dataTypes.OpenRouterModel{}, fmt.Errorf("openrouter request failed: %w", err)
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusOK:
		var key struct {
			Data struct {
				FreeTier bool `json:"is_free_tier"`
			} `json:"data"`
		}
		// The key is good either way; this only decides where to start.
		_ = json.NewDecoder(resp.Body).Decode(&key)

		allModels, err := getOpenRouterConfigData(apiKey)
		if err != nil {
			return dataTypes.OpenRouterModel{}, err
		}
		AllOpenrouterModels = allModels
		return firstOpenRouterModel(allModels, key.Data.FreeTier), nil

	case http.StatusUnauthorized:
		return dataTypes.OpenRouterModel{}, fmt.Errorf("invalid OpenRouter API key")

	case http.StatusForbidden:
		return dataTypes.OpenRouterModel{}, fmt.Errorf("OpenRouter denied access")

	default:
		return dataTypes.OpenRouterModel{}, fmt.Errorf("OpenRouter returned unexpected status: %s", resp.Status)
	}
}

// firstOpenRouterModel picks the model a session starts on: the first one
// listed, or for an account without credits the first free one that calls
// tools and also writes text. A paid model would refuse that account's first
// message, and a free model that only returns tool calls never answers; the
// catalog lists no max_tokens for those.
func firstOpenRouterModel(models []dataTypes.OpenRouterModel, freeTier bool) dataTypes.OpenRouterModel {
	if !freeTier {
		return models[0]
	}

	for _, needs := range [][]string{{"tools", "max_tokens"}, {"tools"}, nil} {
		for _, m := range models {
			free := m.Pricing.Prompt == "0" && m.Pricing.Completion == "0"
			lacks := func(p string) bool { return !slices.Contains(m.SupportedParameters, p) }
			if free && !slices.ContainsFunc(needs, lacks) {
				return m
			}
		}
	}

	return models[0]
}

func getOpenRouterConfigData(apiKey string) ([]dataTypes.OpenRouterModel, error) {
	req, err := http.NewRequest(
		http.MethodGet,
		"https://openrouter.ai/api/v1/models/user",
		nil,
	)
	if err != nil {
		return nil, err
	}

	req.Header.Set("Authorization", "Bearer "+apiKey)

	resp, err := globalRemoteClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("OpenRouter request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("OpenRouter returned %s: %s",
			resp.Status, strings.TrimSpace(string(body)))
	}

	var result dataTypes.OpenRouterModelsResponse

	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("decoding OpenRouter catalog: %w", err)
	}

	if len(result.Data) == 0 {
		return nil, fmt.Errorf("OpenRouter returned an empty model catalog")
	}

	return result.Data, nil
}
