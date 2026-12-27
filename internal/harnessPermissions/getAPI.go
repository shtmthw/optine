package harnessPermissions

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"

	"github.com/shtmthw/optine/internal/dataTypes"

	"strings"
)

// ReadAuth returns the services saved by /connect. A missing or empty auth.json
// means none are saved yet: optine creates it empty on its first start.
func ReadAuth() (dataTypes.AuthConfig, error) {
	var cfg dataTypes.AuthConfig

	if AuthPath == "" {
		return cfg, errors.New("optine config dir unavailable, AuthPath was never resolved")
	}

	data, err := os.ReadFile(AuthPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return cfg, fmt.Errorf("reading auth.json: %w", err)
	}

	if len(bytes.TrimSpace(data)) == 0 {
		return cfg, nil
	}

	if err := json.Unmarshal(data, &cfg); err != nil {
		return cfg, fmt.Errorf("%s is not valid JSON: %w", AuthPath, err)
	}

	return cfg, nil
}

// GetAPIKey returns the stored key for provider.
func GetAPIKey(provider string) (string, error) {
	provider = strings.ToLower(strings.TrimSpace(provider))

	cfg, err := ReadAuth()
	if err != nil {
		return "", err
	}

	connection, exists := cfg.Connections[provider]
	if !exists || strings.TrimSpace(connection.APIKey) == "" {
		return "", fmt.Errorf("no API key saved for %s; run /connect to add one", provider)
	}

	return connection.APIKey, nil
}
