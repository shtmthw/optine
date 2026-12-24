package harnessTools

import (
	"bufio"
	"context"
	"encoding/json"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/shtmthw/optine/internal/harnessPermissions"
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

	raw, _ := json.Marshal(map[string]any{"command": "env"})
	out := bashTool(context.Background(), s, raw, bufio.NewReader(strings.NewReader("y\n")))

	got := map[string]string{}
	for _, line := range strings.Split(out.Text, "\n") {
		if name, value, ok := strings.Cut(line, "="); ok {
			got[name] = value
		}
	}
	want := []string{"http_proxy", "https_proxy", "all_proxy"}
	if runtime.GOOS != "windows" { // where these are the same variables
		want = append(want, "HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY")
	}
	for _, name := range want {
		if !strings.HasPrefix(got[name], "http://127.0.0.1:") || got[name] != got["http_proxy"] {
			t.Errorf("%s = %q, want optine's proxy", name, got[name])
		}
	}
	for name := range got {
		if strings.EqualFold(name, "NO_PROXY") {
			t.Errorf("%s must not be set", name)
		}
	}
}
