package platform

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// mklink makes link lead to the directory target. Unlike a symlink a junction
// needs no privilege, so any program can make one.
func mklink(t *testing.T, link, target string) {
	t.Helper()
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
		t.Fatalf("mklink /J: %v\n%s", err, out)
	}
}

// resolved is a temp dir under its final name (%TEMP% is often a short name).
func resolved(t *testing.T) string {
	t.Helper()
	dir, err := EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func needGitBash(t *testing.T) string {
	t.Helper()
	root, err := GitRoot()
	if err != nil {
		t.Skip(err)
	}
	return root
}

func TestBashPath(t *testing.T) {
	git := needGitBash(t)
	temp := os.TempDir()

	for _, tc := range []struct{ dir, in, want string }{
		{`D:\ws`, "a/b", `D:\ws\a\b`},
		{`D:\ws`, `a\b`, `D:\ws\a\b`},
		{`D:\ws`, ".", `D:\ws`},
		{`D:\ws`, "C:/x/../y", `C:\y`},
		{`D:\ws`, `c:\x`, `c:\x`},
		{`D:\ws`, "/c/x", `C:\x`},
		{`D:\ws`, "/C", `C:\`},
		{`D:\ws`, "/c/../d/x", `D:\x`},
		{`D:\ws`, "/tmp/x", filepath.Join(temp, "x")},
		{`D:\ws`, "/tmpx", filepath.Join(git, "tmpx")},
		{`D:\ws`, "/usr/bin/ls", filepath.Join(git, "usr", "bin", "ls")},
		{`D:\ws`, "/bin/ls", filepath.Join(git, "usr", "bin", "ls")},
		{`D:\ws`, "/", git},
		{`D:\ws`, "../x", `D:\x`},
		// Above a drive are the other drives, not the drive's own root.
		{`D:\`, "../c/x", `C:\x`},
		{`D:\ws`, "../../c/x", `C:\x`},
		// A name with a colon is a file of that name, not a data stream.
		{`D:\ws`, "ab:c", `D:\ws\ab` + bashColon + "c"},
		{`D:\ws`, "C:/a:b", `C:\a` + bashColon + "b"},
		{`\\srv\share\ws`, "a", `\\srv\share\ws\a`},
		{`\\srv\share\ws`, "//srv/share/x", `\\srv\share\x`},
	} {
		got, err := BashPath(tc.dir, tc.in)
		if err != nil || filepath.Clean(got) != filepath.Clean(tc.want) {
			t.Errorf("BashPath(%q, %q) = %q, %v; want %q", tc.dir, tc.in, got, err, tc.want)
		}
	}

	for _, p := range []string{"C:", "C:x", "C:Usersme", "//srv/share/x", `\\srv\share\x`, `\\?\C:\x`, `\\.\PhysicalDrive0`, `..\x`, `a\..\..\x`} {
		if got, err := BashPath(`D:\ws`, p); err == nil {
			t.Errorf("BashPath(%q) = %q, want an error", p, got)
		}
	}
}

// BashPath against the real thing: Git Bash's own cygpath.
func TestBashPathMatchesGitBash(t *testing.T) {
	git := needGitBash(t)
	dir := resolved(t)
	sub := filepath.Join(dir, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}

	for _, from := range []string{sub, `C:\`, `C:\Windows`} {
		for _, p := range []string{
			"x", "a/b", ".", "/c/Windows", "/c", "C:/Windows", `C:\Windows`, "/tmp", "/tmp/x", "/usr/bin", "/bin",
			"/etc/fstab", "/", "../x", "../../x", "../../../../../../../../../../c/Windows", "/c/../tmp/x", `\Windows`,
		} {
			argv, env, err := BashCommand("cygpath -aw '" + p + "'")
			if err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(argv[0], argv[1:]...)
			cmd.Dir = from
			cmd.Env = append(append(os.Environ(), SystemEnv()...), env...)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("cygpath %q: %v\n%s", p, err, out)
			}

			got, err := BashPath(from, p)
			if err != nil {
				t.Errorf("in %s, BashPath(%q): %v; bash says %s", from, p, err, out)
				continue
			}
			if g, w := final(got), final(strings.TrimSpace(string(out))); !strings.EqualFold(g, w) {
				t.Errorf("in %s, BashPath(%q) = %q, but bash opens %q (Git is in %s)", from, p, g, w, git)
			}
		}
	}
}

// final resolves the part of p that exists, so two spellings compare equal.
func final(p string) string {
	p = filepath.Clean(p)
	if real, err := EvalSymlinks(p); err == nil {
		return real
	}
	if parent := filepath.Dir(p); parent != p {
		return filepath.Join(final(parent), filepath.Base(p))
	}
	return p
}

func TestToolPath(t *testing.T) {
	for in, want := range map[string]string{
		"a/b.txt":      "a/b.txt",
		`C:\x\y`:       `C:\x\y`,
		"C:/x/y":       "C:/x/y",
		"/c/Users/a b": `C:\Users\a b`,
		"nullable.go":  "nullable.go",
		"../x":         "../x",
	} {
		if got, err := ToolPath(in); err != nil || got != want {
			t.Errorf("ToolPath(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"C:x", "nul", `a\NUL`, "a/con", "a.txt:stream", ".ssh::$INDEX_ALLOCATION/id", "//srv/share/x", `\\srv\share\x`, `\\?\C:\x`} {
		if got, err := ToolPath(in); err == nil {
			t.Errorf("ToolPath(%q) = %q, want an error", in, got)
		}
	}
}

// Junctions, short names and case all resolve to the one final name, so a
// path cannot pretend to be inside a directory.
func TestEvalSymlinksIsFinal(t *testing.T) {
	dir := resolved(t)
	target := filepath.Join(dir, "Long Directory Name")
	if err := os.MkdirAll(filepath.Join(target, "Inner"), 0o755); err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(target, "Inner")

	link := filepath.Join(dir, "link")
	mklink(t, link, target)
	spellings := []string{
		filepath.Join(link, "Inner"),
		filepath.Join(dir, "LONG DIRECTORY NAME", "inner"),
		filepath.Join(dir, "long directory name", "Inner. "),
		filepath.ToSlash(want),
	}
	if name, err := windows.UTF16PtrFromString(target); err == nil {
		buf := make([]uint16, windows.MAX_PATH)
		if n, err := windows.GetShortPathName(name, &buf[0], uint32(len(buf))); err == nil && n > 0 {
			spellings = append(spellings, filepath.Join(windows.UTF16ToString(buf[:n]), "Inner"))
		}
	}
	for _, p := range spellings {
		if got, err := EvalSymlinks(p); err != nil || got != want {
			t.Errorf("EvalSymlinks(%q) = %q, %v; want %q", p, got, err, want)
		}
	}

	if fi, err := os.Lstat(link); err != nil || !IsLink(link, fi) {
		t.Errorf("a junction is not seen as a link: %v %v", fi, err)
	}
	if fi, err := os.Lstat(target); err != nil || IsLink(target, fi) {
		t.Errorf("a directory is seen as a link: %v", err)
	}
	if _, err := evalWithoutJunctions(filepath.Join(link, "Inner")); err == nil {
		t.Error("the fallback resolver went through a junction")
	}
	if got, err := evalWithoutJunctions(want); err != nil || !strings.EqualFold(got, want) {
		t.Errorf("the fallback resolver = %q, %v; want %q", got, err, want)
	}
	for _, p := range []string{filepath.Join(dir, "nope"), filepath.Join(dir, "nul"), filepath.Join(dir, "nope", "x")} {
		if _, err := EvalSymlinks(p); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("EvalSymlinks(%q) = %v, want not exist", p, err)
		}
	}
}

func TestEvalSymlinksLongPath(t *testing.T) {
	dir := resolved(t)
	for len(dir) < 400 {
		dir = filepath.Join(dir, strings.Repeat("d", 50))
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if got, err := EvalSymlinks(dir); err != nil || got != dir {
		t.Fatalf("EvalSymlinks = %q, %v; want %q", got, err, dir)
	}
}

// A scanner that has the target open for a moment does not fail the write.
func TestRenameWaitsForAnotherProgram(t *testing.T) {
	dir := t.TempDir()
	from, to := filepath.Join(dir, "from"), filepath.Join(dir, "to")
	for _, p := range []string{from, to} {
		if err := os.WriteFile(p, []byte(filepath.Base(p)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	name, err := windows.UTF16PtrFromString(to)
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateFile(name, windows.GENERIC_READ, windows.FILE_SHARE_READ, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(200*time.Millisecond, func() { _ = windows.CloseHandle(h) })

	if err := Rename(from, to); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(to); err != nil || string(got) != "from" {
		t.Fatalf("to = %q, %v", got, err)
	}
}

// Without the privilege for symlinks a link to a directory is a junction, the
// same as the one Windows makes.
func TestJunction(t *testing.T) {
	dir := resolved(t)
	target := filepath.Join(dir, "the target")
	if err := os.Mkdir(target, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, "a.txt"), []byte("a"), 0o600); err != nil {
		t.Fatal(err)
	}

	ours, theirs := filepath.Join(dir, "ours"), filepath.Join(dir, "theirs")
	if err := Junction(target, ours); err != nil {
		t.Fatal(err)
	}
	mklink(t, theirs, target)
	for _, link := range []string{ours, theirs} {
		got, err := os.Readlink(link)
		if err != nil || got != target {
			t.Errorf("%s leads to %q: %v", link, got, err)
		}
		if data, err := os.ReadFile(filepath.Join(link, "a.txt")); err != nil || string(data) != "a" {
			t.Errorf("reading through %s: %q %v", link, data, err)
		}
	}
	if err := os.Remove(ours); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(target, "a.txt")); err != nil {
		t.Errorf("removing the junction removed what it led to: %v", err)
	}
}
