package platform

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

// treeEnv makes the test binary a process that StartTree's test kills: a
// parent that starts a child, or the child, which keeps growing a file.
const treeEnv = "OPTINE_TEST_TREE"

func TestMain(m *testing.M) {
	switch os.Getenv(treeEnv) {
	case "parent":
		cmd := exec.Command(os.Args[0])
		cmd.Args = os.Args
		cmd.Env = append(os.Environ(), treeEnv+"=child")
		if err := cmd.Run(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	case "child":
		f, err := os.OpenFile(os.Args[1], os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			os.Exit(1)
		}
		for range 600 { // a minute at most, should the kill not reach it
			_, _ = f.WriteString(".")
			time.Sleep(100 * time.Millisecond)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func size(path string) int64 {
	fi, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return fi.Size()
}

// kill ends what the command started too, not only the command.
func TestStartTreeKillsGrandchildren(t *testing.T) {
	beat := filepath.Join(t.TempDir(), "beat")
	cmd := exec.CommandContext(t.Context(), os.Args[0], beat)
	cmd.Env = append(os.Environ(), treeEnv+"=parent")

	kill, release, err := StartTree(cmd)
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	for deadline := time.Now().Add(20 * time.Second); size(beat) == 0; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			_ = kill()
			t.Fatal("the grandchild never ran")
		}
	}
	if err := kill(); err != nil {
		t.Fatalf("kill: %v", err)
	}
	if err := cmd.Wait(); err == nil {
		t.Fatal("a killed command reported success")
	}

	time.Sleep(300 * time.Millisecond)
	before := size(beat)
	time.Sleep(500 * time.Millisecond)
	if after := size(beat); after != before {
		t.Fatalf("the grandchild survived: %d bytes, then %d", before, after)
	}
}

// Names that open the same file fold to the same string, and on Linux, where
// they do not, stay apart.
func TestFoldName(t *testing.T) {
	ignoresCase := runtime.GOOS == "darwin" || runtime.GOOS == "windows"
	for _, name := range []string{".ENV", ".Ssh", ".\u017fsh"} {
		lower := map[string]string{".ENV": ".env", ".Ssh": ".ssh", ".\u017fsh": ".ssh"}[name]
		if got := FoldName(name) == FoldName(lower); got != ignoresCase {
			t.Errorf("FoldName(%q) == FoldName(%q) is %v, want %v", name, lower, got, ignoresCase)
		}
	}
	if FoldName(".env") == FoldName(".enw") {
		t.Error("different names fold to the same one")
	}
	if got := FoldName(".ssh. ") == FoldName(".ssh"); got != (runtime.GOOS == "windows") {
		t.Errorf("only Windows ignores trailing dots and spaces, got %v", got)
	}
}

func TestTryLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lock")
	open := func() *os.File {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = f.Close() })
		return f
	}
	a, b := open(), open()

	if err := TryLock(a); err != nil {
		t.Fatalf("a free lock: %v", err)
	}
	if err := TryLock(b); err == nil {
		t.Fatal("a held lock was taken")
	}
	if err := Unlock(a); err != nil {
		t.Fatal(err)
	}
	if err := TryLock(b); err != nil {
		t.Fatalf("a released lock: %v", err)
	}
}

func TestLinkCount(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	count := func() uint64 {
		fi, err := os.Lstat(path)
		if err != nil {
			t.Fatal(err)
		}
		n, ok := LinkCount(path, fi)
		if !ok {
			t.Fatal("no link count")
		}
		return n
	}

	if n := count(); n != 1 {
		t.Fatalf("a new file has %d links", n)
	}
	if err := os.Link(path, filepath.Join(dir, "b")); err != nil {
		t.Fatal(err)
	}
	if n := count(); n != 2 {
		t.Fatalf("a file with two names has %d links", n)
	}
}
