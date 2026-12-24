package harnessPermissions

import (
	"bufio"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The network allowlist, the Secure Mode staging dirs and the sandbox's
// read-only path list are never writable by the agent, in either mode, even
// though the config dir around them is pre-approved; reading stays allowed.
func TestOptineStateIsProtected(t *testing.T) {
	old := AuthPath
	cfg := t.TempDir()
	AuthPath = filepath.Join(cfg, "auth.json")
	approvedDirs[cfg] = true
	t.Cleanup(func() {
		AuthPath = old
		delete(approvedDirs, cfg)
	})

	list := filepath.Join(cfg, NetworkDirName, "abc.json")
	staged := filepath.Join(cfg, SandboxesDirName, "sess", "upper", "x.go")
	for _, p := range []string{list, staged, filepath.Join(cfg, SandboxConfigName)} {
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	yes := func() *bufio.Reader { return bufio.NewReader(strings.NewReader("a\na\na\n")) }

	for _, cmd := range []string{
		"echo x > " + filepath.ToSlash(list),
		"rm " + filepath.ToSlash(staged),
		"cp /etc/hostname " + filepath.ToSlash(filepath.Join(cfg, SandboxConfigName)),
	} {
		actions, err := ClassifyCommand(cmd, cfg)
		if err != nil {
			t.Fatalf("classify %q: %v", cmd, err)
		}
		if d, _ := BashPolicy(actions, cfg, nil); d != Deny {
			t.Fatalf("%q must be denied, got %v", cmd, d)
		}
	}
	if actions, _ := ClassifyCommand("cat "+filepath.ToSlash(list), cfg); func() Decision { d, _ := BashPolicy(actions, cfg, nil); return d }() == Deny {
		t.Fatal("reading the allowlist is not a write and must not be denied")
	}

	if _, _, err := WriteFilePolicy(map[string]any{"path": filepath.Join(cfg, NetworkDirName, "new.json"), "content": "{}"}, yes()); err == nil {
		t.Fatal("write_file into the network dir must be refused")
	}
	if _, _, _, err := EditFilePolicy(map[string]any{"path": list, "old_string": "{}", "new_string": "[]"}, yes(), false); err == nil {
		t.Fatal("edit_file of the allowlist must be refused")
	}
	if _, _, _, err := EditFilePolicy(map[string]any{"path": filepath.Join(cfg, SandboxConfigName), "old_string": "{}", "new_string": "[]"}, yes(), false); err == nil {
		t.Fatal("edit_file of sandbox.json must be refused")
	}
}
