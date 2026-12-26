package harnessSandbox

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/shtmthw/optine/internal/platform"
)

// Multi-step flows that try to break merge, revert, redo, rewind and discard
// by chaining them and by changing files under them at awkward moments.

func mustNotStage(t *testing.T, sb *Sandbox, rel string) {
	t.Helper()
	if got, ok := staged(t, sb, rel); ok {
		t.Fatalf("%s should not be staged, has %q", rel, got)
	}
}

func mustStage(t *testing.T, sb *Sandbox, rel, want string) {
	t.Helper()
	if got, ok := staged(t, sb, rel); !ok || got != want {
		t.Fatalf("%s should be staged as %q, got %q (staged=%v)", rel, want, got, ok)
	}
}

func mustHave(t *testing.T, ws, rel, want string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(ws, rel))
	if err != nil {
		t.Fatalf("workspace %s: %v (want %q)", rel, err, want)
	}
	if string(data) != want {
		t.Fatalf("workspace %s = %q, want %q", rel, data, want)
	}
}

func mergeAll(t *testing.T, sb *Sandbox, afterMessage int) MergeResult {
	t.Helper()
	res, err := sb.Merge(review(t, sb), afterMessage)
	if err != nil {
		t.Fatalf("Merge: %v", err)
	}
	if len(res.Stale)+len(res.Failed) != 0 {
		t.Fatalf("merge left stale or failed items: %+v", res)
	}
	return res
}

// The agent stages the file again after it was merged; /revert restores the
// workspace and keeps the newer staged version, not the merged one.
func TestFlowRevertKeepsNewerStagedVersion(t *testing.T) {
	sb, ws := newSandbox(t, map[string]string{"f.txt": "base\n"})
	mustRun(t, sb, "echo v1 > f.txt")
	mergeAll(t, sb, 1)
	mustRun(t, sb, "echo v2 > f.txt")

	if _, _, _, err := sb.Revert(nil); err != nil {
		t.Fatal(err)
	}
	mustHave(t, ws, "f.txt", "base\n")
	mustStage(t, sb, "f.txt", "v2\n")
}

// Two merges of the same file, then revert, a second revert (refused),
// redo, and a rewind to before both: every step leaves the workspace and the
// staging dir where they should be.
func TestFlowTwoMergesRevertRedoRewind(t *testing.T) {
	sb, ws := newSandbox(t, map[string]string{"f.txt": "base\n"})
	snap(t, sb, 1)
	mustRun(t, sb, "echo v1 > f.txt")
	if n := mergeAll(t, sb, 1).Number; n != 1 {
		t.Fatalf("first merge is #%d", n)
	}
	snap(t, sb, 2)
	mustRun(t, sb, "echo v2 > f.txt")
	if n := mergeAll(t, sb, 2).Number; n != 2 {
		t.Fatalf("second merge is #%d", n)
	}

	if n, _, _, err := sb.Revert(nil); err != nil || n != 2 {
		t.Fatalf("revert undid #%d: %v", n, err)
	}
	mustHave(t, ws, "f.txt", "v1\n")
	mustStage(t, sb, "f.txt", "v2\n")

	if _, _, _, err := sb.Revert(nil); err == nil {
		t.Fatal("a second revert of an undone merge must be refused, not undo #1")
	}
	mustHave(t, ws, "f.txt", "v1\n")

	if n, _, _, err := sb.Redo(nil); err != nil || n != 2 {
		t.Fatalf("redo applied #%d: %v", n, err)
	}
	mustHave(t, ws, "f.txt", "v2\n")
	mustNotStage(t, sb, "f.txt")

	if _, _, err := sb.Rewind(1, 1, nil); err != nil {
		t.Fatal(err)
	}
	mustHave(t, ws, "f.txt", "base\n")
	mustNotStage(t, sb, "f.txt")
	if _, _, _, err := sb.Revert(nil); err == nil {
		t.Fatal("the rewind dropped both merges; there is nothing left to revert")
	}
}

// A rewind past a merge whose file the user edited since asks; keeping the
// user's file leaves it, overwriting puts the old one back. Staging goes
// back to the rewind point either way.
func TestFlowRewindConflict(t *testing.T) {
	for _, overwrite := range []bool{false, true} {
		sb, ws := newSandbox(t, map[string]string{"f.txt": "base\n", "g.txt": "base\n"})
		snap(t, sb, 1)
		mustRun(t, sb, "echo agent > f.txt && echo agent > g.txt")
		snap(t, sb, 2)
		mergeAll(t, sb, 2)
		write(t, filepath.Join(ws, "f.txt"), "user\n")

		var asked []string
		restored, kept, err := sb.Rewind(2, 1, func(p string, notes, diff []string) bool {
			asked = append(asked, p)
			if !strings.Contains(strings.Join(diff, "\n"), "-user") {
				t.Errorf("the conflict diff should show the user's line as replaced: %v", diff)
			}
			return overwrite
		})
		if err != nil || len(asked) != 1 || asked[0] != "f.txt" {
			t.Fatalf("rewind asked %v: %v", asked, err)
		}

		want := "user\n"
		if overwrite {
			want = "base\n"
		}
		mustHave(t, ws, "f.txt", want)
		mustHave(t, ws, "g.txt", "base\n")
		if overwrite != (len(kept) == 0) || len(restored) == 0 {
			t.Fatalf("restored %v kept %v", restored, kept)
		}
		mustStage(t, sb, "f.txt", "agent\n")
		mustStage(t, sb, "g.txt", "agent\n")
	}
}

// A /discard is undone by rewinding past it: staging comes back as it was
// at the start of that message.
func TestFlowRewindPastDiscard(t *testing.T) {
	sb, ws := newSandbox(t, nil)
	snap(t, sb, 1)
	mustRun(t, sb, "echo a > a.txt")
	snap(t, sb, 2)
	if _, err := sb.Discard(); err != nil {
		t.Fatal(err)
	}
	snap(t, sb, 3)
	mustRun(t, sb, "echo b > b.txt")

	if _, _, err := sb.Rewind(2, 1, nil); err != nil {
		t.Fatal(err)
	}
	mustStage(t, sb, "a.txt", "a\n")
	mustNotStage(t, sb, "b.txt")
	mustNotExist(t, filepath.Join(ws, "a.txt"), "the workspace never had a.txt")
}

// After a rewind the next runs reuse the message numbers. A second rewind to
// the same message must use the new run's snapshot and merges, not the ones
// the first rewind dropped.
func TestFlowRewindThenRerun(t *testing.T) {
	sb, ws := newSandbox(t, nil)
	snap(t, sb, 1)
	mustRun(t, sb, "echo a > a.txt")
	snap(t, sb, 2)
	mustRun(t, sb, "echo b > b.txt")
	mergeAll(t, sb, 2)

	if _, _, err := sb.Rewind(2, 1, nil); err != nil {
		t.Fatal(err)
	}
	mustNotExist(t, filepath.Join(ws, "b.txt"), "the first rewind undid the merge")

	snap(t, sb, 2) // message 2 again
	mustRun(t, sb, "echo c > c.txt && rm a.txt")
	items := review(t, sb)
	if _, err := sb.Merge([]Item{find(t, items, "c.txt")}, 2); err != nil {
		t.Fatal(err)
	}
	snap(t, sb, 3)
	mustRun(t, sb, "echo d > d.txt")

	if _, _, err := sb.Rewind(3, 1, nil); err != nil {
		t.Fatal(err)
	}
	mustHave(t, ws, "c.txt", "c\n") // merged after message 2: kept
	mustNotStage(t, sb, "d.txt")
	mustNotStage(t, sb, "a.txt") // deleted in the sandbox, never existed in A: nothing staged

	if _, _, err := sb.Rewind(2, 1, nil); err != nil {
		t.Fatal(err)
	}
	mustNotExist(t, filepath.Join(ws, "c.txt"), "the second rewind undoes the merge made in the rerun")
	mustNotExist(t, filepath.Join(ws, "b.txt"), "the dropped merge must not come back")
	mustStage(t, sb, "a.txt", "a\n")
}

// /revert after a rewind targets the newest merge the rewind kept.
func TestFlowRevertAfterRewind(t *testing.T) {
	sb, ws := newSandbox(t, map[string]string{"f.txt": "base\n", "g.txt": "base\n"})
	snap(t, sb, 1)
	mustRun(t, sb, "echo F > f.txt")
	mergeAll(t, sb, 1)
	snap(t, sb, 2)
	mustRun(t, sb, "echo G > g.txt")
	mergeAll(t, sb, 2)

	if _, _, err := sb.Rewind(2, 1, nil); err != nil {
		t.Fatal(err)
	}
	mustHave(t, ws, "g.txt", "base\n")
	mustHave(t, ws, "f.txt", "F\n")

	n, _, _, err := sb.Revert(nil)
	if err != nil || n != 1 {
		t.Fatalf("revert after rewind undid #%d: %v", n, err)
	}
	mustHave(t, ws, "f.txt", "base\n")
	mustStage(t, sb, "f.txt", "F\n")
}

// /redo only applies the newest merge, and only while it is reverted.
func TestFlowRedoOnlyTheLatest(t *testing.T) {
	sb, ws := newSandbox(t, map[string]string{"f.txt": "base\n", "g.txt": "base\n"})
	mustRun(t, sb, "echo F > f.txt")
	mergeAll(t, sb, 1)
	if _, _, _, err := sb.Revert(nil); err != nil {
		t.Fatal(err)
	}
	if err := sb.Reject(review(t, sb)); err != nil { // reject the restaged f.txt
		t.Fatal(err)
	}
	mustRun(t, sb, "echo G > g.txt")
	mergeAll(t, sb, 1)

	if _, _, _, err := sb.Redo(nil); err == nil {
		t.Fatal("redo must refuse when the newest merge is not reverted")
	}
	mustHave(t, ws, "f.txt", "base\n")

	if _, _, _, err := sb.Revert(nil); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := sb.Redo(nil); err != nil {
		t.Fatal(err)
	}
	mustHave(t, ws, "g.txt", "G\n")
	mustHave(t, ws, "f.txt", "base\n")
}

// /redo after the user changed the file the revert restored asks, and keeps
// the user's file when told to; the agent's version then stays staged.
func TestFlowRedoConflict(t *testing.T) {
	sb, ws := newSandbox(t, map[string]string{"f.txt": "base\n"})
	mustRun(t, sb, "echo agent > f.txt")
	mergeAll(t, sb, 1)
	if _, _, _, err := sb.Revert(nil); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(ws, "f.txt"), "user\n")

	var c conflicts
	if _, _, kept, err := sb.Redo(c.keep); err != nil || len(kept) != 1 || len(c.asked) != 1 {
		t.Fatalf("redo kept %v asked %v: %v", kept, c.asked, err)
	}
	mustHave(t, ws, "f.txt", "user\n")
	mustStage(t, sb, "f.txt", "agent\n")
}

// Reverting and redoing back and forth stays consistent.
func TestFlowRevertRedoCycles(t *testing.T) {
	sb, ws := newSandbox(t, map[string]string{"f.txt": "base\n", "gone.txt": "g\n"})
	mustRun(t, sb, "echo agent > f.txt && rm gone.txt && mkdir -p new/sub && echo n > new/sub/n.txt")
	mergeAll(t, sb, 1)

	for i := 0; i < 4; i++ {
		if _, _, _, err := sb.Revert(nil); err != nil {
			t.Fatalf("cycle %d revert: %v", i, err)
		}
		mustHave(t, ws, "f.txt", "base\n")
		mustHave(t, ws, "gone.txt", "g\n")
		mustNotExist(t, filepath.Join(ws, "new", "sub", "n.txt"), "revert removes merged files")
		if len(review(t, sb)) == 0 {
			t.Fatalf("cycle %d: the reverted changes should be staged again", i)
		}

		if _, _, _, err := sb.Redo(nil); err != nil {
			t.Fatalf("cycle %d redo: %v", i, err)
		}
		mustHave(t, ws, "f.txt", "agent\n")
		mustNotExist(t, filepath.Join(ws, "gone.txt"), "redo deletes it again")
		mustHave(t, ws, "new/sub/n.txt", "n\n")
		if left := review(t, sb); len(left) != 0 {
			t.Fatalf("cycle %d: after redo nothing is staged, got %+v", i, left)
		}
	}
}

// A revert after /discard still restores the workspace and stages the
// merge's changes again, but not what the discard threw away.
func TestFlowDiscardThenRevert(t *testing.T) {
	sb, ws := newSandbox(t, map[string]string{"f.txt": "base\n"})
	mustRun(t, sb, "echo F > f.txt")
	mergeAll(t, sb, 1)
	mustRun(t, sb, "echo g > g.txt")
	if _, err := sb.Discard(); err != nil {
		t.Fatal(err)
	}

	if _, _, _, err := sb.Revert(nil); err != nil {
		t.Fatal(err)
	}
	mustHave(t, ws, "f.txt", "base\n")
	mustStage(t, sb, "f.txt", "F\n")
	mustNotStage(t, sb, "g.txt")
}

// The agent changes a reviewed file before the merge; the stale copy is not
// merged and comes back for a new decision.
func TestFlowAgentChangesAfterReview(t *testing.T) {
	sb, ws := newSandbox(t, map[string]string{"f.txt": "base\n"})
	mustRun(t, sb, "echo reviewed > f.txt")
	items := review(t, sb)
	mustRun(t, sb, "echo sneaky > f.txt")

	res := merge(t, sb, items, nil)
	if len(res.Stale) != 1 || len(res.Merged) != 0 {
		t.Fatalf("result = %+v", res)
	}
	mustHave(t, ws, "f.txt", "base\n")
	mustStage(t, sb, "f.txt", "sneaky\n")
}

// A rejected change the agent makes again comes back for review.
func TestFlowRejectThenRestage(t *testing.T) {
	sb, ws := newSandbox(t, map[string]string{"f.txt": "base\n"})
	mustRun(t, sb, "echo one > f.txt")
	merge(t, sb, nil, review(t, sb))
	mustNotStage(t, sb, "f.txt")

	mustRun(t, sb, "echo two > f.txt")
	items := review(t, sb)
	if len(items) != 1 {
		t.Fatalf("the change made again should be reviewed again: %+v", items)
	}
	mergeAll(t, sb, 1)
	mustHave(t, ws, "f.txt", "two\n")
}

// The agent deleted a file and the user deleted it too: nothing is left to
// review. The agent's pending deletion still hides a file the user brings
// back, until it is merged or rejected.
func TestFlowBothDeleted(t *testing.T) {
	sb, ws := newSandbox(t, map[string]string{"f.txt": "base\n"})
	mustRun(t, sb, "rm f.txt")
	if err := os.Remove(filepath.Join(ws, "f.txt")); err != nil {
		t.Fatal(err)
	}
	if items, unchanged, _ := sb.Review(); len(items) != 0 || unchanged != 1 {
		t.Fatalf("items %+v unchanged %d", items, unchanged)
	}

	write(t, filepath.Join(ws, "f.txt"), "back\n")
	items := review(t, sb)
	if len(items) != 1 || items[0].Changes[0].Kind != Deleted {
		t.Fatalf("the pending deletion should show again: %+v", items)
	}
	merge(t, sb, nil, items)
	out, _ := run(t, sb, "cat f.txt")
	if !strings.Contains(out, "back") {
		t.Fatalf("after rejecting the deletion the sandbox sees the user's file:\n%s", out)
	}
}

// A file the user adds to a directory after the review of its deletion
// survives the merge; the merge reports the directory as not fully applied.
func TestFlowDeletedDirGainsUserFile(t *testing.T) {
	sb, ws := newSandbox(t, map[string]string{"d/a.txt": "a\n"})
	mustRun(t, sb, "rm -r d")
	items := review(t, sb)
	write(t, filepath.Join(ws, "d", "mine.txt"), "mine\n")

	res := merge(t, sb, items, nil)
	if len(res.Failed) != 1 {
		t.Fatalf("result = %+v", res)
	}
	mustHave(t, ws, "d/mine.txt", "mine\n")
}

// Review and merge wait for a running command: they never read or change
// B while the overlay is mounted, and see what the command left behind.
func TestFlowMergeWaitsForRunningCommand(t *testing.T) {
	sb, ws := newSandbox(t, nil)

	done := make(chan struct{})
	go func() {
		defer close(done)
		execute(sb, "sleep 1 && echo late > late.txt", 20*time.Second)
	}()
	time.Sleep(200 * time.Millisecond)

	start := time.Now()
	items := review(t, sb)
	if waited := time.Since(start); waited < 500*time.Millisecond {
		t.Fatalf("Review ran after %s, while the command was still running", waited)
	}
	if len(items) != 1 || items[0].Title != "late.txt" {
		t.Fatalf("Review should see the finished command's file: %+v", items)
	}
	<-done

	mergeAll(t, sb, 1)
	mustHave(t, ws, "late.txt", "late\n")
}

// A content and mode change merges both, and revert restores both.
func TestFlowModeAndContent(t *testing.T) {
	if platform.BackslashPaths {
		t.Skip("Windows has no executable bit")
	}
	sb, ws := newSandbox(t, map[string]string{"run.sh": "echo old\n"})
	mustRun(t, sb, "echo new > run.sh && chmod 755 run.sh")

	items := review(t, sb)
	notes, _ := sb.Show(items[0].Changes[0])
	if items[0].Changes[0].Kind != Modified || !strings.Contains(strings.Join(notes, " "), "0644 -> 0755") || items[0].Risky() == "" {
		t.Fatalf("change %+v notes %v", items[0].Changes[0], notes)
	}
	mergeAll(t, sb, 1)
	if fi, _ := os.Stat(filepath.Join(ws, "run.sh")); fi.Mode().Perm() != 0o755 {
		t.Fatalf("merged mode %v", fi.Mode())
	}

	if _, _, _, err := sb.Revert(nil); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(filepath.Join(ws, "run.sh")); fi.Mode().Perm() != 0o644 {
		t.Fatalf("reverted mode %v", fi.Mode())
	}
	mustHave(t, ws, "run.sh", "echo old\n")
}

// A merge created a directory, then the user put a file in it: undoing the
// merge keeps the directory (and the user's file) instead of failing.
func TestFlowRevertKeepsDirectoryUserFilled(t *testing.T) {
	sb, ws := newSandbox(t, map[string]string{"f.txt": "base\n"})
	mustRun(t, sb, "mkdir newdir && echo F > f.txt")
	mergeAll(t, sb, 1)
	write(t, filepath.Join(ws, "newdir", "mine.txt"), "mine\n")

	_, restored, kept, err := sb.Revert(nil)
	if err != nil {
		t.Fatalf("revert must not fail on a directory the user filled: %v", err)
	}
	mustHave(t, ws, "newdir/mine.txt", "mine\n")
	mustHave(t, ws, "f.txt", "base\n")
	if len(kept) != 1 || kept[0] != "newdir" || len(restored) != 1 {
		t.Fatalf("restored %v kept %v", restored, kept)
	}
}
