package harnessSandbox

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shtmthw/optine/internal/platform"
)

func mustRun(t *testing.T, sb *Sandbox, command string) {
	t.Helper()
	if out, code := run(t, sb, command); code != 0 {
		t.Fatalf("%s: exit %d\n%s", command, code, out)
	}
}

func review(t *testing.T, sb *Sandbox) []Item {
	t.Helper()
	items, _, err := sb.Review()
	if err != nil {
		t.Fatalf("Review: %v", err)
	}
	return items
}

func find(t *testing.T, items []Item, title string) Item {
	t.Helper()
	for _, it := range items {
		if it.Title == title || strings.HasPrefix(it.Title, title) {
			return it
		}
	}
	var titles []string
	for _, it := range items {
		titles = append(titles, it.Title)
	}
	t.Fatalf("no review item %q in %v", title, titles)
	return Item{}
}

func merge(t *testing.T, sb *Sandbox, accepted, rejected []Item) MergeResult {
	t.Helper()
	if err := sb.Reject(rejected); err != nil {
		t.Fatalf("Reject: %v", err)
	}
	res, err := sb.Merge(accepted, 1)
	if err != nil {
		t.Fatalf("Merge: %v", err)
	}
	return res
}

func write(t *testing.T, p, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// The diff is against the workspace as it is at review time: a line the user
// added after the agent's copy shows as removed, so the user sees what the
// merge would overwrite.
func TestReviewDiffIsAgainstCurrentWorkspace(t *testing.T) {
	sb, ws := newSandbox(t, map[string]string{"f.txt": "one\ntwo\n"})
	mustRun(t, sb, "echo agent >> f.txt")
	write(t, filepath.Join(ws, "f.txt"), "one\ntwo\nmine\n")

	items := review(t, sb)
	it := find(t, items, "f.txt")
	if it.Changes[0].Kind != Modified {
		t.Fatalf("kind = %s", it.Changes[0].Kind)
	}
	_, lines := sb.Show(it.Changes[0])
	diff := strings.Join(lines, "\n") + "\n"
	if !strings.Contains(diff, "\n-mine\n") || !strings.Contains(diff, "\n+agent\n") || !strings.Contains(diff, "\n one\n") {
		t.Fatalf("diff should remove the user's line and add the agent's:\n%s", diff)
	}
}

// A file that changed between review and merge is not written; it comes back
// for a fresh decision and stays staged.
func TestChangedSinceReviewIsAskedAgain(t *testing.T) {
	sb, ws := newSandbox(t, map[string]string{"f.txt": "v1\n"})
	mustRun(t, sb, "echo agent > f.txt")

	items := review(t, sb)
	write(t, filepath.Join(ws, "f.txt"), "user edit\n")

	res := merge(t, sb, items, nil)
	if len(res.Stale) != 1 || len(res.Merged) != 0 {
		t.Fatalf("result = %+v", res)
	}
	if got := readFile(t, filepath.Join(ws, "f.txt")); got != "user edit\n" {
		t.Fatalf("the user's edit was overwritten: %q", got)
	}
	if got := readFile(t, filepath.Join(sb.Upper, "f.txt")); got != "agent\n" {
		t.Fatalf("the change should stay staged: %q", got)
	}

	// Reviewed again, it merges.
	res = merge(t, sb, review(t, sb), nil)
	if len(res.Merged) != 1 || readFile(t, filepath.Join(ws, "f.txt")) != "agent\n" {
		t.Fatalf("second merge: %+v", res)
	}
}

// Accepted items reach the workspace with their mode; rejected ones are
// dropped from staging, so the workspace version shows through again; the
// rest stays staged.
func TestMergeAcceptRejectAndKeep(t *testing.T) {
	sb, ws := newSandbox(t, map[string]string{"keep.txt": "k\n", "rej.txt": "r\n", "later.txt": "l\n"})
	mustRun(t, sb, "echo new > new.sh && chmod +x new.sh && echo R >> rej.txt && echo L >> later.txt && rm keep.txt")

	items := review(t, sb)
	res := merge(t, sb,
		[]Item{find(t, items, "new.sh"), find(t, items, "keep.txt")},
		[]Item{find(t, items, "rej.txt")})
	if len(res.Merged) != 2 || res.Number != 1 || len(res.Failed) != 0 {
		t.Fatalf("result = %+v", res)
	}

	if fi, err := os.Stat(filepath.Join(ws, "new.sh")); err != nil || fi.Mode().Perm()&0o111 == 0 && !platform.BackslashPaths {
		t.Fatalf("new.sh should be merged executable: %v %v", fi, err)
	}
	if _, err := os.Stat(filepath.Join(ws, "keep.txt")); !os.IsNotExist(err) {
		t.Fatal("the accepted deletion should remove keep.txt")
	}
	if got := readFile(t, filepath.Join(ws, "rej.txt")); got != "r\n" {
		t.Fatalf("a rejected change must not reach the workspace: %q", got)
	}

	left := review(t, sb)
	if len(left) != 1 || left[0].Title != "later.txt" {
		t.Fatalf("only the undecided change should stay staged, got %+v", left)
	}
	out, _ := run(t, sb, "cat rej.txt")
	if !strings.Contains(out, "r\n") || strings.Contains(out, "R") {
		t.Fatalf("after a reject the sandbox should see the workspace version:\n%s", out)
	}
}

func TestRiskyChangesAreFlagged(t *testing.T) {
	sb, _ := newSandbox(t, map[string]string{"tool.sh": "echo\n", ".git/HEAD": "ref: refs/heads/main\n"})
	mustRun(t, sb, strings.Join([]string{
		"mkdir -p .git/hooks .github/workflows",
		"echo x > .git/hooks/pre-commit",
		"echo x > .git/config",
		"echo 'all:' > Makefile",
		"echo '{}' > package.json",
		"echo 'on: push' > .github/workflows/ci.yml",
		"echo 'export X=1' > .envrc",
		"echo plain > plain.txt",
	}, " && "))
	if !platform.BackslashPaths { // Windows has no executable bit, and Git Bash copies instead of linking
		mustRun(t, sb, "chmod +x tool.sh && ln -s /etc/passwd passwd")
	}

	items := review(t, sb)
	for _, title := range []string{".git/hooks/pre-commit", ".git/config", "Makefile", "package.json", ".github/workflows/ci.yml", ".envrc"} {
		if find(t, items, title).Risky() == "" {
			t.Errorf("%s should be flagged as risky", title)
		}
	}
	if r := find(t, items, "plain.txt").Risky(); r != "" {
		t.Errorf("plain.txt flagged: %s", r)
	}
	if platform.BackslashPaths {
		return
	}
	if link := find(t, items, "passwd"); link.Risky() == "" || !link.Changes[0].Escapes {
		t.Error("a symlink to /etc/passwd points outside the workspace")
	}
	if tool := find(t, items, "tool.sh"); tool.Risky() == "" || tool.Changes[0].Kind != ModeOnly {
		t.Error("chmod alone is a mode change, and an executable bit is risky")
	}
}

// Bulk dirs are one item each, listed after the source files; a deleted
// directory is one item too.
func TestBulkAndDeletedDirsAreGrouped(t *testing.T) {
	sb, ws := newSandbox(t, map[string]string{"old/a.txt": "a\n", "old/sub/b.txt": "b\n"})
	mustRun(t, sb, "mkdir -p node_modules/x node_modules/y && echo 1 > node_modules/x/i.js && echo 2 > node_modules/y/j.js && echo src > main.go && rm -r old")

	items := review(t, sb)
	if len(items) != 3 {
		t.Fatalf("want main.go, old/ and node_modules/ as three items, got %+v", items)
	}
	if items[0].Title != "main.go" || !strings.HasPrefix(items[2].Title, "node_modules/") {
		t.Fatalf("source files first, bulk last: %q, %q, %q", items[0].Title, items[1].Title, items[2].Title)
	}
	if n := len(items[2].Changes); n != 2 {
		t.Fatalf("node_modules/ should hold its 2 files, got %d", n)
	}

	old := find(t, items, "old/")
	res := merge(t, sb, []Item{old}, nil)
	if len(res.Merged) != 1 {
		t.Fatalf("merging the deletion: %+v", res)
	}
	if _, err := os.Stat(filepath.Join(ws, "old")); !os.IsNotExist(err) {
		t.Fatal("old/ should be gone after its deletion is merged")
	}
}

// A merge never writes through a symlink, even one the user put in place
// after the review.
func TestMergeNeverFollowsLinks(t *testing.T) {
	sb, ws := newSandbox(t, nil)
	mustRun(t, sb, "mkdir x && echo y > x/y.txt")
	items := review(t, sb)

	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(ws, "x")); err != nil {
		t.Fatal(err)
	}

	res := merge(t, sb, items, nil)
	if len(res.Failed) == 0 {
		t.Fatalf("writing through the link must fail: %+v", res)
	}
	if _, err := os.Stat(filepath.Join(outside, "y.txt")); !os.IsNotExist(err) {
		t.Fatal("the merge wrote through a symlink")
	}
}

// A file rewritten with the same bytes is no change, and the next merge
// drops it from staging.
func TestUnchangedRewritesAreDropped(t *testing.T) {
	sb, _ := newSandbox(t, map[string]string{"same.txt": "s\n", "other.txt": "o\n"})
	mustRun(t, sb, "cp same.txt t && mv t same.txt && echo O > other.txt")

	items, unchanged, err := sb.Review()
	if err != nil || len(items) != 1 || unchanged != 1 {
		t.Fatalf("items=%v unchanged=%d err=%v", items, unchanged, err)
	}
	merge(t, sb, nil, items)
	if _, err := os.Lstat(filepath.Join(sb.Upper, "same.txt")); !os.IsNotExist(err) {
		t.Fatal("the unchanged copy should be dropped from staging")
	}
}

func TestDiscardThrowsEverythingAway(t *testing.T) {
	sb, ws := newSandbox(t, map[string]string{"a.txt": "a\n"})
	mustRun(t, sb, "echo b > b.txt && rm a.txt")

	paths, err := sb.Discard()
	if err != nil || len(paths) != 2 {
		t.Fatalf("Discard = %v, %v", paths, err)
	}
	if len(review(t, sb)) != 0 || readFile(t, filepath.Join(ws, "a.txt")) != "a\n" {
		t.Fatal("after /discard nothing is staged and the workspace is untouched")
	}
}

// A file replacing a directory, and a directory replacing a file, merge as
// one decision each and leave the workspace as the sandbox saw it.
func TestMergeReplacesKinds(t *testing.T) {
	sb, ws := newSandbox(t, map[string]string{"d/a.txt": "a\n", "d/sub/b.txt": "b\n", "f": "file\n"})
	mustRun(t, sb, "rm -r d && echo now-a-file > d && rm f && mkdir f && echo inner > f/x.txt")

	items := review(t, sb)
	res := merge(t, sb, items, nil)
	if len(res.Failed) != 0 || len(res.Stale) != 0 {
		t.Fatalf("result = %+v", res)
	}
	if got := readFile(t, filepath.Join(ws, "d")); got != "now-a-file\n" {
		t.Fatalf("d should be a file now: %q", got)
	}
	if got := readFile(t, filepath.Join(ws, "f", "x.txt")); got != "inner\n" {
		t.Fatalf("f should be a directory now: %q", got)
	}
	if left := review(t, sb); len(left) != 0 {
		t.Fatalf("nothing should stay staged: %+v", left)
	}
}

// A directory in place of a file is one decision: an empty one is a single
// change that merges without coming back as changed, and a full one takes
// the file's deletion and its entries together, so rejecting it leaves the
// file as it was.
func TestDirectoryReplacingAFileIsOneDecision(t *testing.T) {
	sb, ws := newSandbox(t, map[string]string{"e": "e\n", "f": "f\n"})
	mustRun(t, sb, "rm e f && mkdir e f && echo inner > f/x.txt")

	items := review(t, sb)
	if len(items) != 2 || items[0].Title != "e" || len(items[0].Changes) != 1 || !strings.HasPrefix(items[1].Title, "f/ replaces a file") {
		t.Fatalf("want the item e and the group f/, got %+v", items)
	}
	if risk := items[1].Risky(); !strings.Contains(risk, "a directory replaces this file") {
		t.Fatalf("the group should be flagged, got %q", risk)
	}

	res := merge(t, sb, items[:1], items[1:])
	if len(res.Merged) != 1 || len(res.Stale)+len(res.Failed) != 0 {
		t.Fatalf("merging e: %+v", res)
	}
	if fi, err := os.Lstat(filepath.Join(ws, "e")); err != nil || !fi.IsDir() {
		t.Fatalf("e should be a directory now: %v", err)
	}
	if got := readFile(t, filepath.Join(ws, "f")); got != "f\n" {
		t.Fatalf("the rejected f should be left as it was: %q", got)
	}
	if left := review(t, sb); len(left) != 0 {
		t.Fatalf("nothing should stay staged: %+v", left)
	}
	if out, _ := run(t, sb, "cat f"); !strings.HasPrefix(out, "f\n") {
		t.Fatalf("the sandbox should see the workspace's f again: %q", out)
	}
}

// A replaced directory lists each of the workspace's entries it deletes
// once, also below a directory of it that the agent made a file.
func TestReplacedDirectoryListsEachDeletionOnce(t *testing.T) {
	sb, ws := newSandbox(t, map[string]string{"d/sub/k": "k\n", "d/other": "o\n"})
	mustRun(t, sb, "rm -r d && mkdir d && echo x > d/sub")

	items := review(t, sb)
	seen := map[string]string{}
	for _, it := range items {
		for _, p := range it.Paths() {
			if other, dup := seen[p]; dup {
				t.Fatalf("%s is in %q and in %q", p, other, it.Title)
			}
			seen[p] = it.Title
		}
	}
	for _, p := range []string{"d/other", "d/sub", "d/sub/k"} {
		if seen[p] == "" {
			t.Fatalf("%s is missing from the review: %v", p, seen)
		}
	}

	if res := merge(t, sb, items, nil); len(res.Merged) != len(items) {
		t.Fatalf("merge: %+v", res)
	}
	if got := readFile(t, filepath.Join(ws, "d", "sub")); got != "x\n" {
		t.Fatalf("d/sub should be the agent's file: %q", got)
	}
	if _, err := os.Lstat(filepath.Join(ws, "d", "other")); !os.IsNotExist(err) {
		t.Fatalf("d/other should be deleted: %v", err)
	}
}

// Deleting a symlink is shown as that, not as an empty file.
func TestShowDeletedSymlink(t *testing.T) {
	sb, ws := newSandbox(t, map[string]string{"t": "t\n"})
	if err := os.Symlink("t", filepath.Join(ws, "l")); err != nil {
		t.Fatal(err)
	}
	mustRun(t, sb, "rm l")

	it := find(t, review(t, sb), "l")
	if notes, diff := sb.Show(it.Changes[0]); len(notes) != 1 || notes[0] != "symlink -> t deleted" || diff != nil {
		t.Fatalf("notes=%v diff=%v", notes, diff)
	}
}

// Changes left undecided survive the rebuild of B after a merge: the sandbox
// sees exactly what it saw before, including replaced and deleted paths.
func TestUndecidedChangesSurviveMerge(t *testing.T) {
	sb, _ := newSandbox(t, map[string]string{"d/a.txt": "a\n", "f": "file\n", "gone/x.txt": "x\n", "keep/k.txt": "k\n"})
	mustRun(t, sb, "rm -r d && echo now-a-file > d && rm f && mkdir f && echo inner > f/x.txt && rm -r gone && rm -r keep && mkdir keep && echo new > keep/n.txt && echo other > other.txt")
	before, _ := run(t, sb, "ls -R; cat d f/x.txt keep/n.txt")

	items := review(t, sb)
	res := merge(t, sb, []Item{find(t, items, "other.txt")}, nil)
	if len(res.Merged) != 1 {
		t.Fatalf("result = %+v", res)
	}

	after, _ := run(t, sb, "ls -R; cat d f/x.txt keep/n.txt")
	if before != after {
		t.Fatalf("the sandbox view changed:\nbefore:\n%s\nafter:\n%s", before, after)
	}
	if left := review(t, sb); len(left) != len(items)-1 {
		t.Fatalf("%d items before, %d after merging one", len(items), len(left))
	}
}
