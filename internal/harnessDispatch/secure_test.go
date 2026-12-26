package harnessDispatch

import (
	"bufio"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/shtmthw/optine/internal/harnessPermissions"
	"github.com/shtmthw/optine/internal/harnessSandbox"
	"github.com/shtmthw/optine/internal/platform"
)

// secureWorkspace enables Secure Mode over a fresh workspace holding files,
// or skips when this machine cannot run the sandbox.
func secureWorkspace(t *testing.T, files map[string]string) (*harnessSandbox.Sandbox, string) {
	t.Helper()
	cfg := filepath.Dir(harnessPermissions.AuthPath)
	if err := os.WriteFile(filepath.Join(cfg, harnessPermissions.SandboxConfigName), []byte(`{"readOnly": []}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := harnessSandbox.Check(); err != nil {
		if os.Getenv("OPTINE_REQUIRE_SECURE") != "" {
			t.Fatal(err)
		}
		t.Skipf("secure mode unavailable here: %v", err)
	}

	ws := t.TempDir()
	for rel, content := range files {
		p := filepath.Join(ws, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	sb, err := harnessSandbox.Enable("sess-"+strings.ReplaceAll(t.Name(), "/", "-"), ws)
	if err != nil {
		t.Fatalf("Enable: %v", err)
	}
	t.Cleanup(harnessSandbox.Deactivate)
	t.Cleanup(func() { // overlayfs leaves its work dir with mode 000
		filepath.WalkDir(sb.Dir, func(p string, d os.DirEntry, err error) error {
			if err == nil && d.IsDir() {
				os.Chmod(p, 0o700)
			}
			return nil
		})
		os.RemoveAll(sb.Dir)
	})

	return sb, sb.Root
}

// approveAll answers every prompt with "always".
func approveAll() *bufio.Reader {
	return bufio.NewReader(strings.NewReader(strings.Repeat("a\n", 50)))
}

func dispatch(t *testing.T, tool string, args map[string]any) (string, error) {
	t.Helper()
	return Dispatch(context.Background(), approveAll(), call(tool, args))
}

// The agent writes, then reads its own change back; the workspace on disk is
// unchanged and the change sits in B.
func TestSecureWriteThenReadBack(t *testing.T) {
	sb, ws := secureWorkspace(t, nil)
	path := filepath.Join(ws, "pkg", "new.go")

	out, err := dispatch(t, "write_file", map[string]any{"path": path, "content": "package pkg\n"})
	if err != nil {
		t.Fatalf("write_file: %v", err)
	}
	if strings.Contains(out, sb.Upper) || !strings.Contains(out, "path="+path) {
		t.Fatalf("the reply must name the workspace path, not the staging dir:\n%s", out)
	}

	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("write_file reached the workspace: %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(sb.Upper, "pkg", "new.go")); err != nil || string(data) != "package pkg\n" {
		t.Fatalf("staged copy = %q, %v", data, err)
	}

	out, err = dispatch(t, "read_file", map[string]any{"path": path})
	if err != nil || out != "package pkg\n" {
		t.Fatalf("read_file should return the staged content: %q %v", out, err)
	}

	// write_file never overwrites, in the view too.
	if _, err := dispatch(t, "write_file", map[string]any{"path": path, "content": "x"}); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("second write_file should say the file exists, got %v", err)
	}
}

// edit_file copies the file up into B keeping its mode, edits the copy, and
// leaves no lock file in B or in the workspace.
func TestSecureEditCopiesUp(t *testing.T) {
	sb, ws := secureWorkspace(t, map[string]string{"run.sh": "echo old\n"})
	path := filepath.Join(ws, "run.sh")
	if err := os.Chmod(path, 0o755); err != nil {
		t.Fatal(err)
	}

	if _, err := dispatch(t, "edit_file", map[string]any{"path": path, "old_string": "old", "new_string": "new"}); err != nil {
		t.Fatalf("edit_file: %v", err)
	}

	if data, _ := os.ReadFile(path); string(data) != "echo old\n" {
		t.Fatalf("edit_file changed the workspace: %q", data)
	}
	staged := filepath.Join(sb.Upper, "run.sh")
	fi, err := os.Stat(staged)
	if err != nil || !platform.BackslashPaths && fi.Mode().Perm() != 0o755 {
		t.Fatalf("copy-up should keep the mode: %v %v", fi, err)
	}
	if data, _ := os.ReadFile(staged); string(data) != "echo new\n" {
		t.Fatalf("staged copy = %q", data)
	}

	for _, dir := range []string{ws, sb.Upper} {
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			if strings.HasSuffix(e.Name(), ".lock") {
				t.Fatalf("lock file %s left in %s", e.Name(), dir)
			}
		}
	}

	// A second edit edits the staged copy, not A's version.
	if _, err := dispatch(t, "edit_file", map[string]any{"path": path, "old_string": "new", "new_string": "newer"}); err != nil {
		t.Fatalf("second edit_file: %v", err)
	}
	if data, _ := os.ReadFile(staged); string(data) != "echo newer\n" {
		t.Fatalf("staged copy after second edit = %q", data)
	}
}

// A workspace opened through a link is the workspace, and a link in it is
// still not followed.
func TestSecureWorkspaceByAnotherName(t *testing.T) {
	sb, ws := secureWorkspace(t, map[string]string{"a.txt": "old\n", "d/b.txt": "b\n"})
	link := filepath.Join(t.TempDir(), "link")
	if err := platform.Symlink(ws, link); err != nil {
		t.Fatal(err)
	}
	if err := platform.Symlink(filepath.Join(sb.Root, "d"), filepath.Join(sb.Upper, "inner")); err != nil {
		t.Fatal(err)
	}

	if _, err := dispatch(t, "edit_file", map[string]any{"path": filepath.Join(link, "a.txt"), "old_string": "old", "new_string": "new"}); err != nil {
		t.Fatalf("edit_file: %v", err)
	}
	if data, _ := os.ReadFile(filepath.Join(sb.Upper, "a.txt")); string(data) != "new\n" {
		t.Errorf("staged a.txt = %q", data)
	}
	if out, err := dispatch(t, "read_file", map[string]any{"path": filepath.Join(link, "a.txt")}); err != nil || !strings.Contains(out, "new") {
		t.Errorf("read_file = %q, %v", out, err)
	}
	for _, tool := range []string{"read_file", "edit_file"} {
		if _, err := dispatch(t, tool, map[string]any{"path": filepath.Join(link, "inner", "b.txt"), "old_string": "b", "new_string": "c"}); err == nil || !strings.Contains(err.Error(), "symlink") {
			t.Errorf("%s through a link in the workspace: %v", tool, err)
		}
	}
}

// The file tools are no way around the sandbox: nothing is written outside
// the workspace, nothing is read that sandboxed bash could not read, and
// links are not followed.
func TestSecureFileToolsStayInTheSandbox(t *testing.T) {
	sb, ws := secureWorkspace(t, map[string]string{"a.txt": "a\n"})
	outside := t.TempDir()
	secret := filepath.Join(outside, "secret.txt")
	if err := os.WriteFile(secret, []byte("secret\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := dispatch(t, "write_file", map[string]any{"path": filepath.Join(outside, "x.txt"), "content": "x"}); err == nil {
		t.Fatal("write_file outside the workspace must be refused")
	}
	if _, err := os.Stat(filepath.Join(outside, "x.txt")); !os.IsNotExist(err) {
		t.Fatal("write_file wrote outside the workspace")
	}
	if _, err := dispatch(t, "edit_file", map[string]any{"path": secret, "old_string": "secret", "new_string": "x"}); err == nil {
		t.Fatal("edit_file outside the workspace must be refused")
	}

	// Refused before any prompt: the reader has no answers.
	_, err := Dispatch(context.Background(), bufio.NewReader(strings.NewReader("")), call("read_file", map[string]any{"path": secret}))
	if err == nil || !strings.Contains(err.Error(), "Secure Mode") {
		t.Fatalf("read_file outside what the sandbox mounts must be refused, got %v", err)
	}

	// A link the agent made in the sandbox is not followed. Windows lets it
	// make none, so one is staged for it.
	link := "link.txt"
	if platform.BackslashPaths {
		link = filepath.Join("link", "secret.txt")
		if err := platform.Symlink(outside, filepath.Join(sb.Upper, "link")); err != nil {
			t.Fatal(err)
		}
	} else if out, code := sb.Exec(context.Background(), "ln -s "+secret+" link.txt", 10*time.Second); code != 0 {
		t.Fatalf("ln: %s", out)
	}
	if _, err := dispatch(t, "read_file", map[string]any{"path": filepath.Join(ws, link)}); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("read_file through a staged symlink must be refused, got %v", err)
	}
	if _, err := dispatch(t, "edit_file", map[string]any{"path": filepath.Join(ws, link), "old_string": "secret", "new_string": "x"}); err == nil {
		t.Fatal("edit_file through a staged symlink must be refused")
	}
	if data, _ := os.ReadFile(secret); string(data) != "secret\n" {
		t.Fatalf("the link target changed: %q", data)
	}
}

// A file deleted in the sandbox is gone for read_file, and a directory
// deleted there and recreated by write_file keeps A's old files hidden.
func TestSecureDeletedFilesStayDeleted(t *testing.T) {
	sb, ws := secureWorkspace(t, map[string]string{"old.txt": "old\n", "d/keep.txt": "keep\n"})

	if out, code := sb.Exec(context.Background(), "rm old.txt && rm -r d", 10*time.Second); code != 0 {
		t.Fatalf("rm: %s", out)
	}
	if _, err := dispatch(t, "read_file", map[string]any{"path": filepath.Join(ws, "old.txt")}); err == nil {
		t.Fatal("read_file of a file deleted in the sandbox should fail")
	}

	if _, err := dispatch(t, "write_file", map[string]any{"path": filepath.Join(ws, "old.txt"), "content": "again\n"}); err != nil {
		t.Fatalf("write_file over a deleted file: %v", err)
	}
	if _, err := dispatch(t, "write_file", map[string]any{"path": filepath.Join(ws, "d", "new.txt"), "content": "new\n"}); err != nil {
		t.Fatalf("write_file into a deleted dir: %v", err)
	}
	if _, err := dispatch(t, "read_file", map[string]any{"path": filepath.Join(ws, "d", "keep.txt")}); err == nil {
		t.Fatal("A's file in a deleted and recreated dir must stay hidden")
	}

	out, code := sb.Exec(context.Background(), "cat old.txt d/new.txt; ls d", 10*time.Second)
	if code != 0 || !strings.Contains(out, "again\nnew\nnew.txt") || strings.Contains(out, "keep.txt") {
		t.Fatalf("bash should see what the file tools staged:\n%s", out)
	}
	if data, _ := os.ReadFile(filepath.Join(ws, "d", "keep.txt")); string(data) != "keep\n" {
		t.Fatal("the workspace lost d/keep.txt")
	}
}

// In Secure Mode the memory notebook is the one file outside the workspace
// the agent may read and edit, in place and without a prompt. A symlink or
// hardlink in its place, other config files and write_file stay refused.
func TestSecureMemoryNotebook(t *testing.T) {
	sb, _ := secureWorkspace(t, nil)
	cfg := filepath.Dir(harnessPermissions.AuthPath)
	mem := filepath.Join(cfg, "casualMemory.md")
	if err := os.WriteFile(mem, []byte("- likes tabs\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	noPrompt := func() *bufio.Reader { return bufio.NewReader(strings.NewReader("")) } // a prompt would hit EOF

	if _, err := Dispatch(context.Background(), noPrompt(), call("edit_file", map[string]any{"path": mem, "old_string": "tabs", "new_string": "spaces"})); err != nil {
		t.Fatalf("editing the notebook should need no prompt: %v", err)
	}
	if _, err := Dispatch(context.Background(), noPrompt(), call("edit_file", map[string]any{"path": mem, "new_string": "- uses go\n", "append": true})); err != nil {
		t.Fatalf("appending to the notebook: %v", err)
	}
	if data, _ := os.ReadFile(mem); string(data) != "- likes spaces\n- uses go\n" {
		t.Fatalf("the notebook should be edited in place: %q", data)
	}
	if out, err := Dispatch(context.Background(), noPrompt(), call("read_file", map[string]any{"path": mem})); err != nil || !strings.Contains(out, "likes spaces") {
		t.Fatalf("reading the notebook: %q %v", out, err)
	}
	if items, _, _ := sb.Review(); len(items) != 0 {
		t.Fatalf("a notebook edit is not a staged change: %+v", items)
	}

	other := filepath.Join(cfg, "notes.md")
	if err := os.WriteFile(other, []byte("x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := dispatch(t, "edit_file", map[string]any{"path": other, "old_string": "x", "new_string": "y"}); err == nil {
		t.Fatal("other config files stay refused")
	}
	if _, err := dispatch(t, "write_file", map[string]any{"path": filepath.Join(cfg, "casualMemory2.md"), "content": "x"}); err == nil {
		t.Fatal("write_file outside the workspace stays refused")
	}

	// A link in the notebook's place is not the notebook.
	target := filepath.Join(t.TempDir(), "target.txt")
	if err := os.WriteFile(target, []byte("secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, link := range map[string]func(string, string) error{"symlink": os.Symlink, "hardlink": os.Link} {
		if err := os.Remove(mem); err != nil {
			t.Fatal(err)
		}
		if err := link(target, mem); err != nil {
			t.Fatal(err)
		}
		if _, err := Dispatch(context.Background(), approveAll(), call("edit_file", map[string]any{"path": mem, "old_string": "secret", "new_string": "x"})); err == nil {
			t.Fatalf("a %s at the notebook's path must be refused", name)
		}
		if data, _ := os.ReadFile(target); string(data) != "secret\n" {
			t.Fatalf("editing through a %s changed its target: %q", name, data)
		}
	}
}
