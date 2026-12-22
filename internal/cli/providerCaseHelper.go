package cli

import (
	"context"
	"fmt"
	"log"

	"github.com/shtmthw/optine/internal/harnessPermissions"
	"github.com/shtmthw/optine/internal/provider"
)

// hasKey reports whether /connect has saved a key for the provider.
func hasKey(providerName string) bool {
	_, err := harnessPermissions.GetAPIKey(providerName)
	return err == nil
}

// loadOpenRouterCatalog fills in OpenRouter's models for /model in a session
// that started on another hosted provider.
func loadOpenRouterCatalog() {
	if len(provider.AllOpenrouterModels) > 0 {
		return
	}
	key, err := harnessPermissions.GetAPIKey("openrouter")
	if err != nil {
		return
	}
	if _, err := provider.ValidateOpenRouterKey(key); err != nil {
		log.Printf("OpenRouter models: %v", err)
	}
}

// checkProviderAvailability confirms the selected provider is reachable before
// resuming a session.
func checkProviderAvailability(providerName, modelName string) error {

	switch providerName {

	case "Ollama":
		if err := withSpinner(fmt.Sprintf("Loading %s into Ollama", modelName), func() error {
			return provider.OllamaLoadModel(context.Background(), modelName)
		}); err != nil {
			return fmt.Errorf("error occured while trying to communicate with the local Ollama server, err: %v", err)
		}

	case "vLLM":
		_, err := provider.VLLMGetModelData(context.Background())
		if err != nil {
			return fmt.Errorf("error occured while trying to communicate with the local vLLM server, err: %v", err)
		}

	case "Openrouter":
		key, err := harnessPermissions.GetAPIKey("openrouter")
		if err != nil {
			return err
		}
		if err := withSpinner("Authorizing OpenRouter key", func() error {
			_, validateErr := provider.ValidateOpenRouterKey(key)
			return validateErr
		}); err != nil {
			return fmt.Errorf("error occured while trying to communicate with OpenRouter, err: %v", err)
		}
	case "OpenAI", "Anthropic":
		key, err := harnessPermissions.GetAPIKey(providerName)
		if err != nil {
			return err
		}
		if err := withSpinner(fmt.Sprintf("Authorizing %s key", providerName), func() error {
			_, loadErr := provider.LoadHostedModels(context.Background(), providerName, key)
			return loadErr
		}); err != nil {
			return fmt.Errorf("error occured while trying to communicate with %s, err: %v", providerName, err)
		}
	default:
		return fmt.Errorf("Unrecognized provider, please select any supported providers or connect using /connect.")
	}
	return nil
}
