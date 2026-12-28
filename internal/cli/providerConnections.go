package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"sort"
	"strings"

	"github.com/shtmthw/optine/internal/dataTypes"
	"github.com/shtmthw/optine/internal/harnessPermissions"
	"github.com/shtmthw/optine/internal/provider"
)

// un-authorized API key error
var invalidApiKey = fmt.Errorf("Invalid API key provided, please use a valid API key.")

// selectConnection runs /connect: pick a service and store its API key.
func selectConnection(reader *bufio.Reader) error {
	selectedConnection, err := chooseOption(reader, "Connect a service", connections)
	if err != nil {
		return err
	}

	apiKey, err := readAPIKey(reader, connectionLabel(selectedConnection))
	if err != nil {
		return err
	}

	if err := saveConnection(selectedConnection, apiKey); err != nil {
		return fmt.Errorf("saving the %s key: %w", connectionLabel(selectedConnection), err)
	}

	launcherOut.ok("saved the %s key to %s", connectionLabel(selectedConnection), harnessPermissions.AuthPath)

	switch strings.ToLower(selectedConnection) {
	case "openrouter", "openai", "anthropic":
		launcherOut.info("run /remote to start a session on %s", connectionLabel(selectedConnection))
	case "tavily":
		launcherOut.info("web_search can now use the tavily crawler in new and resumed sessions")
	}

	return nil
}

// connectionLabel is the display name for a connection key.
func connectionLabel(name string) string {
	switch strings.ToLower(name) {
	case "openrouter":
		return "OpenRouter"
	case "openai":
		return "OpenAI"
	case "anthropic":
		return "Anthropic"
	case "tavily":
		return "Tavily"
	}

	return name
}

var modelProviders = map[string]struct{}{
	"openrouter": {},
	"openai":     {},
	"anthropic":  {},
}

// sharedModelEnv is set on a machine that comes with a model, such as the
// website's browser sessions. The model answers as vLLM on localhost:8000, and
// /remote starts on it when no key is saved instead of asking for one. /local
// starts on it right away if it is also the only model in Ollama.
const sharedModelEnv = "OPTINE_SHARED_MODEL"

// filterModelProviderAvailability runs /remote.
func filterModelProviderAvailability(reader *bufio.Reader) error {
	auth, err := harnessPermissions.ReadAuth()
	if err != nil {
		return err
	}

	supportedProviderList := make([]string, 0, len(auth.Connections))

	for provider := range auth.Connections {
		if _, ok := modelProviders[strings.ToLower(provider)]; !ok {
			continue
		}
		supportedProviderList = append(supportedProviderList, provider)
	}

	if len(supportedProviderList) == 0 {
		if os.Getenv(sharedModelEnv) != "" {
			return startVLLM(false)
		}
		return fmt.Errorf("no model provider keys saved yet; run /connect and add an OpenRouter, OpenAI or Anthropic key")
	}

	sort.Strings(supportedProviderList)

	options := make([]option, len(supportedProviderList))
	for i, name := range supportedProviderList {
		options[i] = option{value: name, label: connectionLabel(name)}
	}

	selectedConnection, err := chooseOption(reader, "Remote provider", options)
	if err != nil {
		return err
	}

	apiKey := auth.Connections[strings.ToLower(selectedConnection)].APIKey

	authErr := checkApiAuthentication(reader, strings.ToLower(selectedConnection), apiKey)
	if authErr != nil {
		if errors.Is(authErr, invalidApiKey) {
			return invalidApiKey
		}
		return authErr
	}

	return nil
}

// runSession is a variable so tests can see what /local and /remote start. It is set in
// init because RunAgentSession leads back to /remote.
var runSession func(providerName, modelName string, nativeToolCalling bool, contextLimit int, sessionUID string, fromCLI, localOnly bool) error

func init() { runSession = RunAgentSession }

func checkApiAuthentication(reader *bufio.Reader, providerName, apiKey string) error {
	switch providerName {
	case "openrouter":
		var modelData dataTypes.OpenRouterModel

		err := withSpinner("Authorizing OpenRouter key", func() error {
			model, validateErr := provider.ValidateOpenRouterKey(apiKey)
			if validateErr != nil {
				return validateErr
			}
			modelData = model
			return nil
		})
		if err != nil {
			return err
		}

		hasTools := slices.Contains(modelData.SupportedParameters, "tools")
		launcherOut.ok("OpenRouter key authorized; starting on %s (/model switches)", modelData.ID)
		reportToolSupport(modelData.ID, hasTools)

		return RunAgentSession("Openrouter", modelData.ID, hasTools, modelData.ContextLength, "", false, false)

	case "openai", "anthropic":
		name := connectionLabel(providerName)

		var models []provider.HostedModel
		if err := withSpinner(fmt.Sprintf("Authorizing %s key", name), func() error {
			loaded, err := provider.LoadHostedModels(context.Background(), name, apiKey)
			models = loaded
			return err
		}); err != nil {
			return err
		}
		launcherOut.ok("%s key authorized", name)

		ids := make([]string, len(models))
		for i, m := range models {
			ids[i] = m.ID
		}
		selected, err := selectModel(ids, reader)
		if err != nil {
			return err
		}
		model := models[slices.Index(ids, selected)]

		return runSession(name, model.ID, true, model.ContextLength, "", false, false)

	default:
		return fmt.Errorf("unrecognized model provider, please select a valid and supported model provider")
	}
}
