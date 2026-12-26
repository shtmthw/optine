package harnessSandbox

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// conflicts answers every conflict by keeping the user's file, and records
// that it was asked.
type conflicts struct{ asked []string }

func (c *conflicts) keep(path string, notes, diff []string) bool {
	c.asked = append(c.asked, path)
	return false
}

func snap(t *testing.T, sb *Sandbox, n int) {
	t.Helper()
	if err := sb.SnapshotStaged(n); err != nil {
		t.Fatalf("SnapshotStaged(%d): %v", n, err)
	}
}

func staged(t *testing.T, sb *Sandbox, rel string) (string, bool) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(sb.Upper, rel))
	if os.IsNotExist(err) {
		return "", false
	}
	if err != nil {
		t.Fatal(err)
	}
	return string(data), true
}

// Rewinding to before a file was first staged drops it from B.
func TestRewindBeforeFileExisted(t *testing.T) {
	sb, _ := newSandbox(t, nil)
	snap(t, sb, 1)
	mustRun(t, sb, "echo one > one.txt")
	snap(t, sb, 2)
	mustRun(t, sb, "echo two > two.txt")

	if _, _, err := sb.Rewind(2, 1, nil); err != nil {
		t.Fatalf("Rewind: %v", err)
	}
	if _, ok := staged(t, sb, "two.txt"); ok {
		t.Fatal("two.txt was first staged after message 2 and must be gone")
	}
	if got, ok := staged(t, sb, "one.txt"); !ok || got != "one\n" {
		t.Fatalf("one.txt was staged before message 2 and must stay: %q", got)
	}
}

// Rewinding past a merge undoes it in the workspace and puts the file back in
// B, in its version as of the rewind point, not a later one.
func TestRewindPastMerge(t *testing.T) {
	sb, ws := newSandbox(t, map[string]string{"f.txt": "base\n"})
	snap(t, sb, 1)
	mustRun(t, sb, "echo v1 > f.txt")
	snap(t, sb, 2)
	mustRun(t, sb, "echo v2 > f.txt")

	items := review(t, sb)
	if _, err := sb.Merge(items, 2); err != nil {
		t.Fatal(err)
	}
	if readFile(t, filepath.Join(ws, "f.txt")) != "v2\n" {
		t.Fatal("merge did not write f.txt")
	}

	restored, kept, err := sb.Rewind(2, 1, nil)
	if err != nil || len(kept) != 0 || len(restored) != 1 {
		t.Fatalf("Rewind = %v %v %v", restored, kept, err)
	}
	if got := readFile(t, filepath.Join(ws, "f.txt")); got != "base\n" {
		t.Fatalf("the merge should be undone in the workspace: %q", got)
	}
	if got, ok := staged(t, sb, "f.txt"); !ok || got != "v1\n" {
		t.Fatalf("f.txt should be back in B as of message 2 (v1): %q", got)
	}
}

// A change rejected after the rewind point is back in B for review.
func TestRewindPastRejection(t *testing.T) {
	sb, ws := newSandbox(t, map[string]string{"f.txt": "base\n"})
	mustRun(t, sb, "echo agent > f.txt")
	snap(t, sb, 2)

	if err := sb.Reject(review(t, sb)); err != nil {
		t.Fatal(err)
	}
	if _, ok := staged(t, sb, "f.txt"); ok {
		t.Fatal("rejecting should drop the change")
	}

	if _, _, err := sb.Rewind(2, 1, nil); err != nil {
		t.Fatal(err)
	}
	if got, ok := staged(t, sb, "f.txt"); !ok || got != "agent\n" {
		t.Fatalf("the rejected change should be back for review: %q", got)
	}
	if readFile(t, filepath.Join(ws, "f.txt")) != "base\n" {
		t.Fatal("the workspace must be untouched")
	}
}

// /revert after the user edited a merged file asks, and keeps the user's file
// when told to; untouched files are restored and go back into B.
func TestRevertNeverOverwritesUserEdits(t *testing.T) {
	sb, ws := newSandbox(t, map[string]string{"mine.txt": "base\n", "other.txt": "base\n"})
	mustRun(t, sb, "echo agent > mine.txt && echo agent > other.txt")
	if _, err := sb.Merge(review(t, sb), 1); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(ws, "mine.txt"), "edited after merge\n")

	var c conflicts
	n, restored, kept, err := sb.Revert(c.keep)
	if err != nil || n != 1 {
		t.Fatalf("Revert = %d %v %v %v", n, restored, kept, err)
	}
	if len(c.asked) != 1 || c.asked[0] != "mine.txt" || len(kept) != 1 {
		t.Fatalf("revert must ask about the edited file only: asked %v kept %v", c.asked, kept)
	}
	if got := readFile(t, filepath.Join(ws, "mine.txt")); got != "edited after merge\n" {
		t.Fatalf("the user's edit was overwritten: %q", got)
	}
	if got := readFile(t, filepath.Join(ws, "other.txt")); got != "base\n" {
		t.Fatalf("other.txt should be reverted: %q", got)
	}
	if got, ok := staged(t, sb, "other.txt"); !ok || got != "agent\n" {
		t.Fatalf("the reverted change should be back in B for review: %q", got)
	}

	if _, _, _, err := sb.Revert(nil); err == nil {
		t.Fatal("a reverted merge cannot be reverted twice")
	}

	// /redo applies it again and drops it from staging.
	if _, _, _, err := sb.Redo(nil); err != nil {
		t.Fatalf("Redo: %v", err)
	}
	if readFile(t, filepath.Join(ws, "other.txt")) != "agent\n" {
		t.Fatal("redo should apply other.txt again")
	}
	if _, ok := staged(t, sb, "other.txt"); ok {
		t.Fatal("after redo other.txt is merged, not staged")
	}
}

// A B snapshot keeps whiteouts and opaque directories, and restoring it
// recreates them so the sandbox sees exactly the same tree.
func TestStagedSnapshotKeepsOverlayMetadata(t *testing.T) {
	sb, _ := newSandbox(t, map[string]string{"gone.txt": "g\n", "d/old.txt": "o\n"})
	mustRun(t, sb, "rm gone.txt && rm -r d")
	mustRun(t, sb, "mkdir d && echo new > d/new.txt && echo x > x.txt")
	before, _ := run(t, sb, "ls -R")
	snap(t, sb, 3)

	mustRun(t, sb, "echo later > later.txt && echo back > gone.txt")
	if err := sb.restoreStaged(mustManifest(t, sb, 3)); err != nil {
		t.Fatalf("restore: %v", err)
	}

	fi, err := os.Lstat(filepath.Join(sb.Upper, "gone.txt"))
	if err != nil || !isWhiteout(filepath.Join(sb.Upper, "gone.txt"), fi) {
		t.Fatalf("gone.txt should be a whiteout again: %v %v", fi, err)
	}
	if !isOpaque(filepath.Join(sb.Upper, "d")) {
		t.Fatal("d should be opaque again")
	}
	after, _ := run(t, sb, "ls -R")
	if before != after || strings.Contains(after, "old.txt") || strings.Contains(after, "later.txt") {
		t.Fatalf("restored view differs:\nbefore:\n%s\nafter:\n%s", before, after)
	}
}

func mustManifest(t *testing.T, sb *Sandbox, n int) map[string]entry {
	t.Helper()
	m, err := sb.loadManifest(stagedID(n))
	if err != nil {
		t.Fatal(err)
	}
	return m
}
