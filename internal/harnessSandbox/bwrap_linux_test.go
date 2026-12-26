package harnessSandbox

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Every reason the sandbox cannot be built is an error; Enable then leaves
// Secure Mode off rather than running bash unsandboxed.
func TestCheckFailsClosed(t *testing.T) {
	withConfig(t)
	old := systemBwrap
	t.Cleanup(func() { systemBwrap = old })

	fake := func(script string) string {
		p := filepath.Join(t.TempDir(), "bwrap")
		if err := os.WriteFile(p, []byte("#!/bin/sh\n"+script), 0o755); err != nil {
			t.Fatal(err)
		}
		return p
	}

	for name, tc := range map[string]struct{ bwrap, want string }{
		"missing":      {filepath.Join(t.TempDir(), "nope"), "not installed"},
		"no overlay":   {fake(`case "$1" in --version) echo bubblewrap 0.4.0;; *) echo usage;; esac`), "cannot mount overlays"},
		"launch fails": {fake(`case "$1" in --version) echo bubblewrap 9.9;; --help) echo --overlay-src;; *) echo "no userns" >&2; exit 1;; esac`), "failed to start"},
	} {
		t.Run(name, func(t *testing.T) {
			systemBwrap = tc.bwrap
			t.Setenv("PATH", t.TempDir())

			if _, _, err := Check(); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Check() = %v, want an error mentioning %q", err, tc.want)
			}
			if sb, err := Enable("sess-x", t.TempDir()); err == nil || sb != nil || Active() != nil {
				t.Fatalf("Enable must fail closed, got %v %v", sb, err)
			}
		})
	}
}

// The sandbox cannot make new namespaces to get privileges back.
func TestEscapePrivileges(t *testing.T) {
	sb, _, _ := escapeSandbox(t, nil)

	if out, code := run(t, sb, "unshare -U true"); code == 0 {
		t.Fatalf("a nested user namespace was allowed:\n%s", out)
	}
	if out, _ := run(t, sb, "grep CapEff /proc/self/status"); !strings.Contains(out, "0000000000000000") {
		t.Fatalf("the sandbox has capabilities:\n%s", out)
	}
}
