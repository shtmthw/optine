package harnessCore

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/mattthew/optine/internal/harnessPermissions"
)

// TestMain gives the package a temporary config dir, so no test writes saved
// tool output into the real ~/.config/optine.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "optine-harnessCore-test-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	harnessPermissions.AuthPath = filepath.Join(dir, "auth.json")
	code := m.Run()

	os.RemoveAll(dir)
	os.Exit(code)
}
