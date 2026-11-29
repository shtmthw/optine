package harnessTools

import (
	"bufio"
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mattthew/optine/internal/harnessPermissions"
)

// Casual Mode bash is pointed at optine's proxy through the proxy variables,
// and NO_PROXY is never set.
func TestCasualBashUsesTheProxy(t *testing.T) {
	old := harnessPermissions.AuthPath
	harnessPermissions.AuthPath = filepath.Join(t.TempDir(), "auth.json")
	t.Cleanup(func() { harnessPermissions.AuthPath = old })

	auditPath, err := harnessPermissions.DefaultAuditPath()
	if err != nil {
		t.Fatal(err)
	}
	s, err := harnessPermissions.NewBashSession(t.TempDir(), auditPath)
	if err != nil {
		t.Fatal(err)
	}

	raw, _ := json.Marshal(map[string]any{"command": "printenv HTTPS_PROXY http_proxy NO_PROXY"})
	out := bashTool(context.Background(), s, raw, bufio.NewReader(strings.NewReader("y\n")))

	lines := strings.Split(strings.TrimSpace(out.Text), "\n")
	if len(lines) < 3 || !strings.HasPrefix(lines[0], "http://127.0.0.1:") || lines[0] != lines[1] {
		t.Fatalf("bash should get the proxy variables:\n%s", out.Text)
	}
	if !strings.Contains(out.Text, "[exit code 1]") {
		t.Fatalf("NO_PROXY must not be set (printenv exits 1 for a missing variable):\n%s", out.Text)
	}
}
