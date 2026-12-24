package harnessPermissions

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shtmthw/optine/internal/platform"
)

// bashForm writes a host path the way Git Bash prints it: /c/dir/file.
func bashForm(p string) string {
	return "/" + strings.ToLower(p[:1]) + filepath.ToSlash(p[2:])
}

func needGitBash(t *testing.T) {
	t.Helper()
	if _, _, err := platform.BashCommand(""); err != nil {
		t.Skip(err)
	}
}

// Every way to write a path outside the workspace is asked about or denied,
// and no way to write one inside is.
func TestWindowsPathsAreClassifiedByWhereTheyLead(t *testing.T) {
	needGitBash(t)
	root, outside := quietTempDir(t), quietTempDir(t)
	secret := filepath.Join(outside, "secret.txt")
	for _, p := range []string{secret, filepath.Join(root, "in.txt")} {
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", filepath.Join(root, "door"), outside).CombinedOutput(); err != nil {
		t.Fatalf("mklink /J: %v\n%s", err, out)
	}
	rel, err := filepath.Rel(root, secret)
	if err != nil {
		t.Fatal(err)
	}

	for _, p := range []string{
		filepath.ToSlash(secret),
		`'` + secret + `'`,
		bashForm(secret),
		"/tmp/x",
		filepath.ToSlash(rel),
		"door/secret.txt", // a junction inside the workspace
		`'door\secret.txt'`,
		"door/*.txt",
		`'\Windows\win.ini'`,
		"/etc/passwd",
		"//localhost/c$/Windows/win.ini",
		`'\\localhost\c$\Windows\win.ini'`,
		"C:Windows",
	} {
		if d := decide(t, "cat "+p, root); d == Allow {
			t.Errorf("cat %s was allowed, it is outside the workspace", p)
		}
	}
	for _, p := range []string{
		"in.txt", "./in.txt", "IN.TXT", `'.\in.txt'`,
		filepath.ToSlash(filepath.Join(root, "in.txt")),
		`"` + strings.ReplaceAll(filepath.Join(root, "in.txt"), `\`, `\\`) + `"`,
		bashForm(filepath.Join(root, "in.txt")),
		"*.txt",
	} {
		if d := decide(t, "cat "+p, root); d != Allow {
			t.Errorf("cat %s: %v, it is inside the workspace", p, d)
		}
	}
}

func TestWindowsCommandForms(t *testing.T) {
	needGitBash(t)
	root := quietTempDir(t)

	for cmd, want := range map[string]Decision{
		`grep -rn 'process\.env' .`:      Allow,
		`ls | grep '\.go$'`:              Allow,
		`grep -n '// TODO' a.go`:         Allow,
		`grep 'x' '\Users\me\notes.txt'`: Ask,
		`cat .env`:                       Deny,
		`cat '.\.env'`:                   Deny,
		`cat 'sub\.ssh\id_rsa'`:          Deny,
		`diff '--from-file=..\x' a`:      Deny,
		`cat *'\.env'`:                   Deny,
		`'.\tool.exe'`:                   Ask,
		`echo x > nul`:                   Deny,
		`ls 2>NUL`:                       Deny,
		`echo x > out.txt`:               Allow,
	} {
		if d := decide(t, cmd, root); d != want {
			t.Errorf("%s: %v, want %v", cmd, d, want)
		}
	}

	if _, err := ClassifyCommand("ls 2>nul", root); err == nil || !strings.Contains(err.Error(), "/dev/null") {
		t.Errorf("the error should point to /dev/null, got %v", err)
	}
	if _, err := ClassifyCommand(`cat C:\Users\me\x`, root); err == nil || !strings.Contains(err.Error(), "forward slashes") {
		t.Errorf("the error should say how to write the path, got %v", err)
	}
}

func TestWriteFileRefusesAJunctionParent(t *testing.T) {
	root, outside := quietTempDir(t), quietTempDir(t)
	link := filepath.Join(root, "door")
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, outside).CombinedOutput(); err != nil {
		t.Fatalf("mklink /J: %v\n%s", err, out)
	}
	if _, _, err := WriteFilePolicy(map[string]any{"path": filepath.Join(link, "a.txt"), "content": "x"}, answerReader("y")); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("writing through a junction must be refused, got %v", err)
	}
}

// The file tools take the paths bash prints.
func TestFileToolsTakeBashPaths(t *testing.T) {
	dir := quietTempDir(t)
	path := filepath.Join(dir, "a.txt")
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := ReadFilePolicy(map[string]any{"path": bashForm(path)}, answerReader("y")); err != nil || got != path {
		t.Fatalf("read_file %s = %q, %v; want %q", bashForm(path), got, err, path)
	}
	for _, p := range []string{path + ":stream", "nul", `\\localhost\c$\Windows\win.ini`} {
		if _, err := ReadFilePolicy(map[string]any{"path": p}, answerReader("y")); err == nil {
			t.Errorf("read_file %s must be refused", p)
		}
	}
}
