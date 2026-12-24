package harnessPermissions

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// /tmp is itself a symlink on macOS. Files can be written below it, and the
// approval is for where they really are; other symlinks stay refused.
func TestWriteFileBelowASystemLink(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "optine-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	got, _, err := WriteFilePolicy(map[string]any{"path": filepath.Join(dir, "a.txt"), "content": "x"}, answerReader("y"))
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join("/private", dir, "a.txt"); got != want {
		t.Fatalf("resolved to %q, want %q", got, want)
	}

	link := filepath.Join(dir, "link")
	if err := os.Symlink(t.TempDir(), link); err != nil {
		t.Fatal(err)
	}
	if _, _, err := WriteFilePolicy(map[string]any{"path": filepath.Join(link, "a.txt"), "content": "x"}, answerReader("y")); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("a symlink parent must be refused, got %v", err)
	}
}
