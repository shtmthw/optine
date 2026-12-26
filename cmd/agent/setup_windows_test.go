package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/shtmthw/optine/internal/harnessPermissions"
)

// useSetup gives the optine that keeps its config below home the Secure Mode
// setup of this computer.
func useSetup(t *testing.T, home string) {
	t.Helper()
	rel := filepath.Join("optine", harnessPermissions.SandboxAccountName)
	data, err := os.ReadFile(filepath.Join(os.Getenv("APPDATA"), rel))
	if err != nil {
		t.Fatal(err)
	}
	copied := filepath.Join(home, "AppData", "Roaming", rel)
	if err := os.MkdirAll(filepath.Dir(copied), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(copied, data, 0o600); err != nil {
		t.Fatal(err)
	}
}
