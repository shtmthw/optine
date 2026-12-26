package harnessSandbox

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/shtmthw/optine/internal/platform"
)

// These tests need no sandbox: a Go function stands in for the command.

func copySandbox(t *testing.T, files map[string]string) *Sandbox {
	t.Helper()
	dir, err := platform.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	sb := &Sandbox{Root: filepath.Join(dir, "my work"), Dir: filepath.Join(dir, "state")}
	sb.Upper = filepath.Join(sb.Dir, "upper")
	for _, d := range []string{sb.Root, sb.Upper} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for rel, content := range files {
		write(t, filepath.Join(sb.Root, filepath.FromSlash(rel)), content)
	}
	if sb.copy, err = newMirror(t.TempDir(), sb.Root); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sb.copy.close() })

	return sb
}

// inCopy runs fn on the copy as a command would run in it.
func inCopy(t *testing.T, sb *Sandbox, fn func(tree string)) string {
	t.Helper()
	text, _ := sb.runInCopy(context.Background(), "", func(string) (string, int) {
		fn(sb.copy.tree)
		return "", 0
	})

	return text
}

func remove(t *testing.T, p string) {
	t.Helper()
	if err := os.RemoveAll(p); err != nil {
		t.Fatal(err)
	}
}

func TestPathsIntoTheCopyAndBack(t *testing.T) {
	const (
		root = "/Users/m/my app"
		tree = "/private/var/folders/x/T/optine-run-1/w/my app"
		tmp  = "/private/var/folders/x/T/optine-run-1/tmp"
	)
	p := newPathMap(root, tree, tmp, false)

	for in, want := range map[string]string{
		`cat "/Users/m/my app/a.txt"`:           `cat "` + tree + `/a.txt"`,
		`cat /Users/m/my\ app/a.txt`:            `cat /private/var/folders/x/T/optine-run-1/w/my\ app/a.txt`,
		`cd '/Users/m/my app' && ls`:            `cd '` + tree + `' && ls`,
		`tool --out="/Users/m/my app/b"`:        `tool --out="` + tree + `/b"`,
		`cat "/Users/m/my app2/a"`:              `cat "/Users/m/my app2/a"`,
		`cat "/Users/m/my app.bak"`:             `cat "/Users/m/my app.bak"`,
		`cat "/old/Users/m/my app/a"`:           `cat "/old/Users/m/my app/a"`,
		`go build -o /tmp/x && /tmp/x`:          `go build -o ` + tmp + `/x && ` + tmp + `/x`,
		`cc -I/tmp/inc src/tmp/a.c ./tmp /tmpx`: `cc -I` + tmp + `/inc src/tmp/a.c ./tmp /tmpx`,
		`cat /private/tmp/x`:                    `cat ` + tmp + `/x`,
		`sed 's/tmp/x/' a`:                      `sed 's/tmp/x/' a`,
	} {
		if got := p.toRun(in); got != want {
			t.Errorf("toRun(%s)\n got %s\nwant %s", in, got, want)
		}
	}

	for in, want := range map[string]string{
		tree + "/a.go:3: oops":                              root + "/a.go:3: oops",
		"/var/folders/x/T/optine-run-1/w/my app/a":          root + "/a",
		`/private/var/folders/x/T/optine-run-1/w/my\ app/a`: `/Users/m/my\ app/a`,
		"wrote " + tmp + "/x":                               "wrote /tmp/x",
		"/var/folders/x/T/other":                            "/var/folders/x/T/other",
	} {
		if got := p.toHost(in); got != want {
			t.Errorf("toHost(%s)\n got %s\nwant %s", in, got, want)
		}
	}
}

func TestWindowsPathsIntoTheCopyAndBack(t *testing.T) {
	const (
		root = `C:\Users\M\app`
		tree = `C:\ProgramData\optine\x\optine-run-1\w\app`
	)
	p := newPathMap(root, tree, "", true)

	for in, want := range map[string]string{
		`cat C:/Users/M/app/a.txt`:     `cat C:/ProgramData/optine/x/optine-run-1/w/app/a.txt`,
		`cat c:/users/m/APP/a.txt`:     `cat C:/ProgramData/optine/x/optine-run-1/w/app/a.txt`,
		`cat 'C:\Users\M\app\a.txt'`:   `cat 'C:\ProgramData\optine\x\optine-run-1\w\app\a.txt'`,
		`cd /c/Users/M/app && ls`:      `cd /c/ProgramData/optine/x/optine-run-1/w/app && ls`,
		`echo C:\\Users\\M\\app\\a`:    `echo C:\\ProgramData\\optine\\x\\optine-run-1\\w\\app\\a`,
		`cat C:/Users/M/app2/a /tmp/x`: `cat C:/Users/M/app2/a /tmp/x`,
	} {
		if got := p.toRun(in); got != want {
			t.Errorf("toRun(%s)\n got %s\nwant %s", in, got, want)
		}
	}
	for in, want := range map[string]string{
		`c:\programdata\optine\x\optine-run-1\w\app\a.go`: `C:\Users\M\app\a.go`,
		`/c/ProgramData/optine/x/optine-run-1/w/app`:      `/c/Users/M/app`,
	} {
		if got := p.toHost(in); got != want {
			t.Errorf("toHost(%s)\n got %s\nwant %s", in, got, want)
		}
	}
}

// The model reads and writes the workspace's own path, wherever the command
// really ran, also in the text files a tool leaves behind.
func TestCopyKeepsTheWorkspacePath(t *testing.T) {
	sb := copySandbox(t, map[string]string{"a.txt": "a\n"})

	var ran string
	text, code := sb.runInCopy(context.Background(), `cat "`+filepath.Join(sb.Root, "a.txt")+`"`, func(command string) (string, int) {
		ran = command
		write(t, filepath.Join(sb.copy.tree, "cache.txt"), "dir="+sb.copy.tree+"\n")
		write(t, filepath.Join(sb.copy.tree, "bin.dat"), "\x00"+sb.copy.tree)
		return "in " + sb.copy.tree, 0
	})
	if code != 0 || text != "in "+sb.Root {
		t.Fatalf("output = %q, exit %d", text, code)
	}
	if ran != `cat "`+filepath.Join(sb.copy.tree, "a.txt")+`"` {
		t.Fatalf("ran %s", ran)
	}
	mustStage(t, sb, "cache.txt", "dir="+sb.Root+"\n")
	mustStage(t, sb, "bin.dat", "\x00"+sb.copy.tree)

	// The copy keeps its own path, and the difference is no change.
	inCopy(t, sb, func(tree string) {
		if got := readFile(t, filepath.Join(tree, "cache.txt")); got != "dir="+tree+"\n" {
			t.Errorf("the copy's file changed: %q", got)
		}
	})
	mustStage(t, sb, "cache.txt", "dir="+sb.Root+"\n")
}

// Files a command leaves alone are never staged, and changes on either side
// show up in the next command.
func TestCopyFollowsWorkspaceAndStaging(t *testing.T) {
	sb := copySandbox(t, map[string]string{"a.txt": "a\n", "d/b.txt": "b\n", "d/c.txt": "c\n"})

	inCopy(t, sb, func(string) {})
	if n := len(review(t, sb)); n != 0 {
		t.Fatalf("a command that changed nothing staged %d items", n)
	}

	write(t, filepath.Join(sb.Root, "a.txt"), "user's\n")
	remove(t, filepath.Join(sb.Root, "d", "b.txt"))
	inCopy(t, sb, func(tree string) {
		if got := readFile(t, filepath.Join(tree, "a.txt")); got != "user's\n" {
			t.Errorf("a.txt = %q", got)
		}
		if _, err := os.Lstat(filepath.Join(tree, "d", "b.txt")); !os.IsNotExist(err) {
			t.Errorf("d/b.txt is still in the copy: %v", err)
		}
		write(t, filepath.Join(tree, "a.txt"), "agent's\n")
		remove(t, filepath.Join(tree, "d"))
	})
	mustHave(t, sb.Root, "a.txt", "user's\n")
	mustStage(t, sb, "a.txt", "agent's\n")
	if fi, err := os.Lstat(filepath.Join(sb.Upper, "d")); err != nil || !isWhiteout(filepath.Join(sb.Upper, "d"), fi) {
		t.Fatalf("d should be deleted as a whole: %v", err)
	}

	// Staged back to nothing, the copy shows the workspace again.
	remove(t, sb.Upper)
	if err := os.Mkdir(sb.Upper, 0o700); err != nil {
		t.Fatal(err)
	}
	inCopy(t, sb, func(tree string) {
		mustHave(t, tree, "a.txt", "user's\n")
		mustHave(t, tree, "d/c.txt", "c\n")
	})
	if n := len(review(t, sb)); n != 0 {
		t.Fatalf("resetting staged %d items", n)
	}
}

// What the sandbox leaves in the copy is not trusted: a link out of it is
// staged as a link and never read or written through.
func TestCopyNeverFollowsLinksOut(t *testing.T) {
	outside := t.TempDir()
	write(t, filepath.Join(outside, "secret.txt"), "secret\n")
	if err := os.Symlink(outside, filepath.Join(t.TempDir(), "probe")); err != nil {
		t.Skipf("no symlinks here: %v", err)
	}
	sb := copySandbox(t, map[string]string{"d/secret.txt": "mine\n", "f.txt": "f\n"})

	inCopy(t, sb, func(tree string) {
		remove(t, filepath.Join(tree, "d"))
		if err := os.Symlink(outside, filepath.Join(tree, "d")); err != nil {
			t.Fatal(err)
		}
		remove(t, filepath.Join(tree, "f.txt"))
		if err := os.Symlink(filepath.Join(outside, "secret.txt"), filepath.Join(tree, "f.txt")); err != nil {
			t.Fatal(err)
		}
	})
	for _, rel := range []string{"d", "f.txt"} {
		if fi, err := os.Lstat(filepath.Join(sb.Upper, rel)); err != nil || fi.Mode()&fs.ModeSymlink == 0 {
			t.Fatalf("%s should be staged as a link: %v %v", rel, fi, err)
		}
	}

	// The next sync replaces the links; it must not write or delete behind them.
	remove(t, sb.Upper)
	if err := os.Mkdir(sb.Upper, 0o700); err != nil {
		t.Fatal(err)
	}
	inCopy(t, sb, func(tree string) { mustHave(t, tree, "d/secret.txt", "mine\n") })
	if got := readFile(t, filepath.Join(outside, "secret.txt")); got != "secret\n" {
		t.Fatalf("the file outside changed: %q", got)
	}
}

// A process that outlived its command can change the copy between two
// commands. That change is staged for review like any other.
func TestLateChangesAreStaged(t *testing.T) {
	sb := copySandbox(t, map[string]string{"a.txt": "a\n"})
	inCopy(t, sb, func(string) {})
	write(t, filepath.Join(sb.copy.tree, "late.txt"), "late\n")
	inCopy(t, sb, func(string) {})
	mustStage(t, sb, "late.txt", "late\n")
}

// A file that cannot be read is named, not staged as deleted, and turns up
// once it can be read.
func TestUnreadableFilesAreNamed(t *testing.T) {
	if platform.BackslashPaths || os.Getuid() == 0 {
		t.Skip("file modes do not stop this user from reading")
	}
	sb := copySandbox(t, map[string]string{"open.txt": "o\n", "locked.txt": "l\n"})
	if err := os.Chmod(filepath.Join(sb.Root, "locked.txt"), 0); err != nil {
		t.Fatal(err)
	}

	if text := inCopy(t, sb, func(string) {}); !strings.Contains(text, "could not be read: locked.txt") {
		t.Fatalf("the model should be told: %q", text)
	}
	if n := len(review(t, sb)); n != 0 {
		t.Fatalf("%d items staged", n)
	}

	if err := os.Chmod(filepath.Join(sb.Root, "locked.txt"), 0o600); err != nil {
		t.Fatal(err)
	}
	inCopy(t, sb, func(tree string) { mustHave(t, tree, "locked.txt", "l\n") })
}

// Read-only directories are copied with their contents, changed by the sync
// when the workspace changes, and keep their mode.
func TestCopyOfReadOnlyDirectories(t *testing.T) {
	if platform.BackslashPaths {
		t.Skip("Windows has no such mode")
	}
	sb := copySandbox(t, map[string]string{"ro/sub/a.txt": "a\n"})
	dirs := []string{filepath.Join(sb.Root, "ro", "sub"), filepath.Join(sb.Root, "ro")}
	chmod := func(mode fs.FileMode) {
		for _, d := range dirs {
			if err := os.Chmod(d, mode); err != nil {
				t.Fatal(err)
			}
		}
	}
	chmod(0o555)
	t.Cleanup(func() {
		chmod(0o755)
		removeTree(sb.Upper)
	})

	inCopy(t, sb, func(tree string) { mustHave(t, tree, "ro/sub/a.txt", "a\n") })

	chmod(0o755)
	write(t, filepath.Join(sb.Root, "ro", "sub", "b.txt"), "b\n")
	remove(t, filepath.Join(sb.Root, "ro", "sub", "a.txt"))
	chmod(0o555)
	inCopy(t, sb, func(tree string) {
		mustHave(t, tree, "ro/sub/b.txt", "b\n")
		mustNotExist(t, filepath.Join(tree, "ro", "sub", "a.txt"), "the workspace no longer has it")
		if fi, err := os.Stat(filepath.Join(tree, "ro", "sub")); err != nil || fi.Mode().Perm() != 0o555 {
			t.Errorf("ro/sub in the copy: %v %v", fi, err)
		}
		// The agent opens it, writes and closes it again.
		sub := filepath.Join(tree, "ro", "sub")
		if err := os.Chmod(sub, 0o755); err != nil {
			t.Fatal(err)
		}
		write(t, filepath.Join(sub, "c.txt"), "c\n")
		if err := os.Chmod(sub, 0o555); err != nil {
			t.Fatal(err)
		}
	})
	mustStage(t, sb, "ro/sub/c.txt", "c\n")
	if n := len(review(t, sb)); n != 1 {
		t.Fatalf("%d items staged, want c.txt alone", n)
	}
}

// A rename that only changes case is one file, not a file and its deletion.
func TestCaseOnlyRename(t *testing.T) {
	if platform.FoldName("A") != platform.FoldName("a") {
		t.Skip("names differ by case here")
	}
	sb := copySandbox(t, map[string]string{"readme.md": "r\n", "Dir/x.txt": "x\n"})
	inCopy(t, sb, func(tree string) {
		if err := os.Rename(filepath.Join(tree, "readme.md"), filepath.Join(tree, "README.md")); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(filepath.Join(tree, "Dir"), filepath.Join(tree, "dir")); err != nil {
			t.Fatal(err)
		}
		write(t, filepath.Join(tree, "README.md"), "new\n")
	})
	inCopy(t, sb, func(tree string) {
		mustHave(t, tree, "README.md", "new\n")
		mustHave(t, tree, "dir/x.txt", "x\n")
	})
	for _, it := range review(t, sb) {
		for _, c := range it.Changes {
			if c.Kind == Deleted {
				t.Errorf("%s is staged as deleted", c.Path)
			}
		}
	}
}

// Run dirs of processes that are gone are removed; the ones in use are not.
func TestStaleRunDirs(t *testing.T) {
	base := t.TempDir()
	dead, lock, err := newRunDir(base)
	if err != nil {
		t.Fatal(err)
	}
	_ = lock.Close()
	alive, lock, err := newRunDir(base)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	mustNotExist(t, dead, "its process is gone")

	_, other, err := newRunDir(base)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if _, err := os.Stat(alive); err != nil {
		t.Fatalf("a dir in use was removed: %v", err)
	}
}

// Interrupting the first, longest sync ends it, and runs nothing.
func TestInterruptedSync(t *testing.T) {
	sb := copySandbox(t, map[string]string{"a.txt": "a\n"})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	text, code := sb.runInCopy(ctx, "", func(string) (string, int) {
		t.Error("the command ran")
		return "", 0
	})
	if code == 0 || !strings.HasPrefix(text, "not run: ") {
		t.Fatalf("%q, exit %d", text, code)
	}
}

// Times and modes are copied: build tools compare them.
func TestCopyKeepsTimesAndModes(t *testing.T) {
	sb := copySandbox(t, map[string]string{"run.sh": "x\n"})
	p := filepath.Join(sb.Root, "run.sh")
	when := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
	if err := os.Chmod(p, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, when, when); err != nil {
		t.Fatal(err)
	}
	want, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	inCopy(t, sb, func(tree string) {
		fi, err := os.Stat(filepath.Join(tree, "run.sh"))
		if err != nil || !fi.ModTime().Equal(when) || fi.Mode() != want.Mode() {
			t.Errorf("the copy is %v %v, want %v %v (%v)", fi.Mode(), fi.ModTime(), want.Mode(), when, err)
		}
	})
}
