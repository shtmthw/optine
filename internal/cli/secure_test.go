package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/shtmthw/optine/internal/approval"
	"github.com/shtmthw/optine/internal/harnessPermissions"
	"github.com/shtmthw/optine/internal/harnessProxy"
	"github.com/shtmthw/optine/internal/harnessSandbox"
	"github.com/shtmthw/optine/internal/harnessSession"
	"github.com/shtmthw/optine/internal/harnessSnapshotter"
	"github.com/shtmthw/optine/internal/platform"
	"github.com/shtmthw/optine/internal/slashCommands"
	"github.com/shtmthw/optine/internal/tui"
)

// In a Secure Mode test this binary is the sandbox's network relay.
func TestMain(m *testing.M) {
	if code, ok := harnessSandbox.RunHelper(os.Args[1:]); ok {
		os.Exit(code)
	}
	os.Exit(m.Run())
}

// secureConfig points the config dir at a temp dir with no extra read-only
// paths, or skips when the sandbox cannot run here.
func secureConfig(t *testing.T) {
	t.Helper()
	old := harnessPermissions.AuthPath
	cfg := t.TempDir()
	harnessPermissions.AuthPath = filepath.Join(cfg, "auth.json")
	t.Cleanup(func() { harnessPermissions.AuthPath = old })
	if err := os.WriteFile(filepath.Join(cfg, harnessPermissions.SandboxConfigName), []byte(`{"readOnly": []}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := harnessSandbox.Check(); err != nil {
		if os.Getenv("OPTINE_REQUIRE_SECURE") != "" {
			t.Fatal(err)
		}
		t.Skipf("secure mode unavailable here: %v", err)
	}
}

// secureSession is a session turned to Secure Mode with /sandb over a fresh
// workspace holding files, or skips when the sandbox cannot run here.
func secureSession(t *testing.T, files map[string]string) (*harnessSession.Session, *harnessSandbox.Sandbox) {
	t.Helper()
	secureConfig(t)

	ws := t.TempDir()
	for rel, content := range files {
		writeRevertTestFile(t, filepath.Join(ws, rel), content)
	}

	return secureSessionFor(t, &harnessSession.Session{UID: "sess-cli", Directory: ws})
}

// secureSessionFor turns sess to Secure Mode with /sandb; secureConfig must
// have run.
func secureSessionFor(t *testing.T, sess *harnessSession.Session) (*harnessSession.Session, *harnessSandbox.Sandbox) {
	t.Helper()

	var commands []slashCommands.Command
	oldNotify, oldSet := notifyCommands, setSecure
	notifyCommands = func(c []slashCommands.Command) { commands = c }
	setSecure = func(int) {}

	runSandb(sess)
	sb := harnessSandbox.Active()
	if !sess.Secure || sb == nil || sess.SecureFrom != sess.TotalUserMessages+1 {
		t.Fatalf("/sandb did not turn Secure Mode on: secure=%v sandbox=%v from=%d", sess.Secure, sb, sess.SecureFrom)
	}
	if _, ok := slashCommands.Lookup(commands, "/review"); !ok {
		t.Fatalf("/sandb should switch the palette to the Secure Mode commands, got %v", commands)
	}

	t.Cleanup(func() {
		harnessSandbox.Deactivate()
		clearDecisions()
		notifyCommands, setSecure = oldNotify, oldSet
		filepath.WalkDir(sb.Dir, func(p string, d os.DirEntry, err error) error { // overlayfs leaves a mode 000 dir
			if err == nil && d.IsDir() {
				os.Chmod(p, 0o700)
			}
			return nil
		})
	})

	return sess, sb
}

func answers(lines ...string) *bufio.Reader {
	return bufio.NewReader(strings.NewReader(strings.Join(lines, "\n") + "\n"))
}

func sandboxRun(t *testing.T, sb *harnessSandbox.Sandbox, command string) {
	t.Helper()
	if out, code := sb.Exec(context.Background(), command, 30*time.Second); code != 0 {
		t.Fatalf("%s: %s", command, out)
	}
}

// notes joins every note the model was sent.
func notes(sess *harnessSession.Session) string {
	var all []string
	for _, m := range sess.Messages {
		if m.Kind == harnessSession.KindNote {
			all = append(all, m.Content)
		}
	}
	return strings.Join(all, "\n")
}

func lastNote(sess *harnessSession.Session) string {
	for i := len(sess.Messages) - 1; i >= 0; i-- {
		if sess.Messages[i].Kind == harnessSession.KindNote {
			return sess.Messages[i].Content
		}
	}
	return ""
}

// /review asks about every change, merges only the accepted ones, removes
// the rejected ones from staging and tells the model which were rejected.
func TestReviewMergesAcceptedAndReportsRejected(t *testing.T) {
	sess, sb := secureSession(t, map[string]string{"keep.txt": "k\n", "rej.txt": "r\n"})
	sandboxRun(t, sb, "echo K > keep.txt && echo R > rej.txt")

	// decide each; accept keep.txt; reject rej.txt; then /merge
	runReview(context.Background(), sess, answers("e", "y", "r"))
	runMerge(context.Background(), sess, answers("m"))

	if data, _ := os.ReadFile(filepath.Join(sess.Directory, "keep.txt")); string(data) != "K\n" {
		t.Fatalf("keep.txt should be merged: %q", data)
	}
	if data, _ := os.ReadFile(filepath.Join(sess.Directory, "rej.txt")); string(data) != "r\n" {
		t.Fatalf("rej.txt was rejected: %q", data)
	}
	if items, _, _ := sb.Review(); len(items) != 0 {
		t.Fatalf("nothing should stay staged, got %+v", items)
	}
	note := notes(sess)
	if !strings.Contains(note, "rejected your staged changes to rej.txt") || !strings.Contains(note, "merged into the user's files: keep.txt") {
		t.Fatalf("the model should be told what was merged and rejected: %q", note)
	}
}

// Without an explicit answer nothing is accepted: an unclear answer skips
// the item, and declining the merge writes nothing.
func TestReviewNeverAcceptsByDefault(t *testing.T) {
	sess, sb := secureSession(t, map[string]string{"a.txt": "a\n"})
	sandboxRun(t, sb, "echo A > a.txt")

	runReview(context.Background(), sess, answers("", ""))
	runReview(context.Background(), sess, answers("y"))

	if data, _ := os.ReadFile(filepath.Join(sess.Directory, "a.txt")); string(data) != "a\n" {
		t.Fatalf("nothing may reach the workspace without a merge: %q", data)
	}

	// /merge applies the decision kept from the review.
	runMerge(context.Background(), sess, answers("m"))
	if data, _ := os.ReadFile(filepath.Join(sess.Directory, "a.txt")); string(data) != "A\n" {
		t.Fatalf("/merge should apply the accepted change: %q", data)
	}
}

// /revert undoes the merge and stages its changes again; /discard throws
// staged changes away after confirmation.
func TestSecureRevertAndDiscard(t *testing.T) {
	sess, sb := secureSession(t, map[string]string{"a.txt": "a\n"})
	sandboxRun(t, sb, "echo A > a.txt")
	runReview(context.Background(), sess, answers("y"))
	runMerge(context.Background(), sess, answers("m"))

	secureRestore(sess, answers(), false)
	if data, _ := os.ReadFile(filepath.Join(sess.Directory, "a.txt")); string(data) != "a\n" {
		t.Fatalf("/revert should undo the merge: %q", data)
	}
	if items, _, _ := sb.Review(); len(items) != 1 {
		t.Fatalf("the reverted change should be staged again: %+v", items)
	}

	runDiscard(sess, answers("c"))
	if items, _, _ := sb.Review(); len(items) != 1 {
		t.Fatal("cancelling /discard must keep the staged change")
	}
	runDiscard(sess, answers("d"))
	if items, _, _ := sb.Review(); len(items) != 0 {
		t.Fatalf("/discard should empty staging: %+v", items)
	}
	if !strings.Contains(lastNote(sess), "discarded") {
		t.Fatalf("the model should be told: %q", lastNote(sess))
	}
}

// /rewind in Secure Mode undoes the merges since the picked message and puts
// staging back as it was when that message started.
func TestSecureRewind(t *testing.T) {
	sess, sb := secureSession(t, nil)

	run := func(message, command string) {
		t.Helper()
		if err := sb.SnapshotStaged(sess.TotalUserMessages + 1); err != nil {
			t.Fatal(err)
		}
		sess.AppendUser(message)
		sandboxRun(t, sb, command)
		sess.Messages = append(sess.Messages, harnessSession.Message{Role: "assistant", Content: "done"})
	}
	run("one", "echo 1 > a.txt")
	run("two", "echo 2 > b.txt")
	runReview(context.Background(), sess, answers("b")) // accept both plain files
	runMerge(context.Background(), sess, answers("m"))

	if _, err := os.Stat(filepath.Join(sess.Directory, "b.txt")); err != nil {
		t.Fatalf("b.txt should be merged: %v", err)
	}

	if _, _, err := rewindMessages(1, sess, sess.Directory, t.TempDir()); err != nil {
		t.Fatalf("rewind: %v", err)
	}
	for _, name := range []string{"a.txt", "b.txt"} {
		if _, err := os.Stat(filepath.Join(sess.Directory, name)); !os.IsNotExist(err) {
			t.Fatalf("the merge after message 2 should be undone, %s is still there", name)
		}
	}
	items, _, _ := sb.Review()
	if len(items) != 1 || items[0].Title != "a.txt" {
		t.Fatalf("staging should be as at the start of message 2 (a.txt only), got %+v", items)
	}
}

// reviewScreen stands in for the conversation: it keeps every block shown,
// and what is left on screen after updates and removals.
type reviewScreen struct {
	shown  []tui.ReviewBlock
	screen []tui.ReviewBlock
}

func captureReview(t *testing.T) *reviewScreen {
	t.Helper()
	rs := &reviewScreen{}
	oldShow, oldUpdate, oldRemove := showReview, updateReview, removeReview
	showReview = func(b tui.ReviewBlock) {
		rs.shown = append(rs.shown, b)
		rs.screen = append(rs.screen, b)
	}
	updateReview = func(b tui.ReviewBlock) {
		rs.shown = append(rs.shown, b)
		for i := range rs.screen {
			if rs.screen[i].Key == b.Key {
				rs.screen[i] = b
				return
			}
		}
		rs.screen = append(rs.screen, b)
	}
	removeReview = func(key string) {
		kept := rs.screen[:0]
		for _, b := range rs.screen {
			if b.Key != key {
				kept = append(kept, b)
			}
		}
		rs.screen = kept
	}
	t.Cleanup(func() { showReview, updateReview, removeReview = oldShow, oldUpdate, oldRemove })
	return rs
}

// left is the screen after a command: only small lists of what happened,
// no list of staged changes and no diffs.
func (rs *reviewScreen) left(t *testing.T) []tui.ReviewRow {
	t.Helper()
	var rows []tui.ReviewRow
	for _, b := range rs.screen {
		if b.Title != "" || len(b.Diff) > 0 {
			t.Fatalf("a review block stayed on screen after it was answered: %+v", b)
		}
		rows = append(rows, b.Rows...)
	}
	return rows
}

func rowKinds(rows []tui.ReviewRow) string {
	var out []string
	for _, r := range rows {
		out = append(out, r.Kind+" "+strings.Fields(r.Text)[0])
	}
	return strings.Join(out, ", ")
}

func readWS(sess *harnessSession.Session, name string) string {
	data, err := os.ReadFile(filepath.Join(sess.Directory, name))
	if err != nil {
		return "<missing>"
	}
	return string(data)
}

// The review shows a summary list, then each file as a diff of your file
// now against the staged one.
func TestReviewShowsSummaryAndDiffs(t *testing.T) {
	rs := captureReview(t)
	sess, sb := secureSession(t, map[string]string{"a.txt": "base\n"})
	risky := "n.sh"
	if platform.BackslashPaths { // no executable bit there
		risky = "setup.py"
	}
	sandboxRun(t, sb, "echo agent > a.txt && echo new > "+risky+" && chmod +x "+risky)

	runReview(context.Background(), sess, answers("e", "s", "s"))

	blocks := &rs.shown
	if len(*blocks) < 3 {
		t.Fatalf("want a summary and two files, got %+v", *blocks)
	}
	summary := (*blocks)[0]
	if summary.Title != "Secure Mode review" || len(summary.Rows) != 2 || summary.Rows[1].Risk == "" {
		t.Fatalf("summary = %+v", summary)
	}
	file := (*blocks)[1]
	diff := strings.Join(file.Diff, "\n")
	if file.Title != "a.txt" || !strings.Contains(diff, "-base") || !strings.Contains(diff, "+agent") {
		t.Fatalf("a.txt block = %+v", file)
	}
	var flagged bool
	for _, b := range *blocks {
		flagged = flagged || (b.Title == risky && b.Risk != "")
	}
	if !flagged {
		t.Fatalf("the new program should be flagged: %+v", *blocks)
	}
	if got := rowKinds(rs.left(t)); got != "" {
		t.Fatalf("skipping changes nothing, so nothing should be left: %s", got)
	}
}

// Decisions made in /review do not survive a /revert, which changes what is
// staged: /merge afterwards reviews again instead of applying them.
func TestDecisionsDoNotOutliveStagingChanges(t *testing.T) {
	captureReview(t)
	sess, sb := secureSession(t, map[string]string{"a.txt": "a\n"})
	sandboxRun(t, sb, "echo A > a.txt")
	runReview(context.Background(), sess, answers("y"))
	runMerge(context.Background(), sess, answers("m"))

	sandboxRun(t, sb, "echo b > b.txt")
	runReview(context.Background(), sess, answers("y")) // b.txt accepted, not merged

	secureRestore(sess, answers(), false)
	runMerge(context.Background(), sess, answers("c")) // cancels the fresh review

	if got := readWS(sess, "b.txt"); got != "<missing>" {
		t.Fatalf("a decision made before /revert was applied after it: b.txt = %q", got)
	}
}

// /merge after the agent changed a decided file does not merge the version
// that was not reviewed: it shows the new one and asks again.
func TestMergeAsksAgainAfterAgentChange(t *testing.T) {
	rs := captureReview(t)
	sess, sb := secureSession(t, map[string]string{"a.txt": "base\n"})
	sandboxRun(t, sb, "echo reviewed > a.txt")
	runReview(context.Background(), sess, answers("y"))

	sandboxRun(t, sb, "echo changed > a.txt")
	rs.shown, rs.screen = nil, nil
	runMerge(context.Background(), sess, answers("m", "y", "m"))

	if got := readWS(sess, "a.txt"); got != "changed\n" {
		t.Fatalf("a.txt = %q, want the re-reviewed version", got)
	}
	var reshown bool
	for _, b := range rs.shown {
		if b.Title == "a.txt" && strings.Contains(strings.Join(b.Diff, "\n"), "+changed") {
			reshown = true
		}
	}
	if !reshown {
		t.Fatalf("the changed file should be shown again before it is merged: %+v", rs.shown)
	}
	if got := rowKinds(rs.left(t)); got != "merged a.txt" {
		t.Fatalf("after the merge only its outcome is left: %s", got)
	}
}

// An interrupted review merges nothing.
func TestInterruptedReviewMergesNothing(t *testing.T) {
	captureReview(t)
	sess, sb := secureSession(t, map[string]string{"a.txt": "a\n"})
	sandboxRun(t, sb, "echo A > a.txt")

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	runReview(ctx, sess, answers("y", "m"))

	if got := readWS(sess, "a.txt"); got != "a\n" {
		t.Fatalf("an interrupted review merged: %q", got)
	}
}

// /rewind to a message from before /sandb undoes the merges, empties
// staging, and restores the Casual runs' files with the usual snapshots.
func TestRewindAcrossSecureModeStart(t *testing.T) {
	captureReview(t)
	ws := t.TempDir()
	writeRevertTestFile(t, filepath.Join(ws, "f.txt"), "v0\n")
	configDir := t.TempDir()
	cas := &harnessSession.Session{UID: "sess-cli", Directory: ws}
	store := snapshotStore(cas, configDir)

	casualRun := func(message string, change func()) {
		n := cas.TotalUserMessages + 1
		if err := harnessSnapshotter.Track(ws, store, fmt.Sprintf("%s-before-%d", cas.UID, n)); err != nil {
			t.Fatal(err)
		}
		cas.AppendUser(message)
		change()
		cas.Messages = append(cas.Messages, harnessSession.Message{Role: "assistant", Content: "done"})
		if err := harnessSnapshotter.Track(ws, store, fmt.Sprintf("%s-after-%d", cas.UID, n)); err != nil {
			t.Fatal(err)
		}
	}
	casualRun("one", func() { writeRevertTestFile(t, filepath.Join(ws, "f.txt"), "v1\n") })
	casualRun("two", func() { writeRevertTestFile(t, filepath.Join(ws, "g.txt"), "g\n") })

	secureConfig(t)
	sess, sb := secureSessionFor(t, cas)
	if sess.SecureFrom != 3 {
		t.Fatalf("SecureFrom = %d", sess.SecureFrom)
	}
	if err := sb.SnapshotStaged(3); err != nil {
		t.Fatal(err)
	}
	sess.AppendUser("three")
	sandboxRun(t, sb, "echo v3 > f.txt && echo s > s.txt")
	sess.Messages = append(sess.Messages, harnessSession.Message{Role: "assistant", Content: "done"})
	runReview(context.Background(), sess, answers("b"))
	runMerge(context.Background(), sess, answers("m"))
	if got := readWS(sess, "s.txt"); got != "s\n" {
		t.Fatalf("setup: s.txt = %q", got)
	}

	if _, _, err := rewindMessages(2, sess, ws, configDir); err != nil {
		t.Fatalf("rewind: %v", err)
	}
	for name, want := range map[string]string{"f.txt": "v1\n", "g.txt": "<missing>", "s.txt": "<missing>"} {
		if got := readWS(sess, name); got != want {
			t.Fatalf("%s = %q, want %q", name, got, want)
		}
	}
	if items, _, _ := sb.Review(); len(items) != 0 {
		t.Fatalf("staging should be empty before Secure Mode started: %+v", items)
	}
	if !sess.Secure || sess.SecureFrom != 2 {
		t.Fatalf("Secure Mode stays on and starts at the next message: secure=%v from=%d", sess.Secure, sess.SecureFrom)
	}
}

// On Windows /sandb offers the setup the computer needs first. Nothing is set
// up, and Secure Mode stays off, unless the user picks it.
func TestSandbOffersSetup(t *testing.T) {
	oldPick, oldEnable, oldSetup := pickOption, enableSandbox, setUpComputer
	t.Cleanup(func() { pickOption, enableSandbox, setUpComputer = oldPick, oldEnable, oldSetup })

	for name, tc := range map[string]struct {
		pick    string
		picked  bool
		fails   bool
		setups  int
		enables int
	}{
		"cancelled":    {"", false, false, 0, 1},
		"not now":      {"no", true, false, 0, 1},
		"set up":       {"yes", true, false, 1, 2},
		"setup failed": {"yes", true, true, 1, 1},
	} {
		t.Run(name, func(t *testing.T) {
			setups, enables := 0, 0
			pickOption = func(string, []tui.EffortChoice) (string, bool) { return tc.pick, tc.picked }
			enableSandbox = func(string, string) (*harnessSandbox.Sandbox, error) {
				enables++
				return nil, fmt.Errorf("unavailable: %w", harnessSandbox.ErrNeedsSetup)
			}
			setUpComputer = func() error {
				setups++
				if tc.fails {
					return errors.New("the administrator prompt was declined")
				}
				return nil
			}

			sess := &harnessSession.Session{UID: "sess-setup", Directory: t.TempDir()}
			runSandb(sess)
			if sess.Secure || setups != tc.setups || enables != tc.enables {
				t.Fatalf("secure=%v, %d setups, %d tries; want off, %d and %d", sess.Secure, setups, enables, tc.setups, tc.enables)
			}
		})
	}
}

// /network allows every domain in Casual Mode only.
func TestNetworkSwitchIsCasualOnly(t *testing.T) {
	old := pickOption
	t.Cleanup(func() { pickOption = old; harnessProxy.SetAllowAll(false) })
	pickOption = func(string, []tui.EffortChoice) (string, bool) { return "all", true }

	runNetwork(&harnessSession.Session{Directory: t.TempDir()})
	if !harnessProxy.AllowAll() {
		t.Fatal("/network should allow every domain in Casual Mode")
	}
	harnessProxy.SetAllowAll(false)
	runNetwork(&harnessSession.Session{Secure: true})
	if harnessProxy.AllowAll() {
		t.Fatal("/network must not allow every domain in Secure Mode")
	}
}

// questions records every prompt's question while the test runs.
type questions struct{ asked []string }

func (q *questions) ApprovalRequested() { q.asked = append(q.asked, approval.Question()) }

func recordQuestions(t *testing.T) *questions {
	t.Helper()
	q := &questions{}
	approval.Set(q)
	t.Cleanup(func() { approval.Set(nil) })
	return q
}

// Rejecting drops the change from staging at once and never asks about
// merging anything into the workspace.
func TestRejectOnlyNeverAsksToMerge(t *testing.T) {
	captureReview(t)
	q := recordQuestions(t)
	sess, sb := secureSession(t, map[string]string{"a.txt": "a\n"})
	sandboxRun(t, sb, "echo A > a.txt")

	runReview(context.Background(), sess, answers("r"))

	if len(q.asked) != 1 || q.asked[0] != "Accept or reject a.txt?" {
		t.Fatalf("a review with only a rejection must ask nothing else, asked %q", q.asked)
	}
	if items, _, _ := sb.Review(); len(items) != 0 {
		t.Fatalf("the rejected change should be gone from staging: %+v", items)
	}
	if got := readWS(sess, "a.txt"); got != "a\n" {
		t.Fatalf("rejecting must not touch the workspace: %q", got)
	}
	out, _ := sb.Exec(context.Background(), "cat a.txt", 10*time.Second)
	if !strings.Contains(out, "a\n") || strings.Contains(out, "A\n") {
		t.Fatalf("after the rejection the sandbox sees your file again:\n%s", out)
	}
	if !strings.Contains(notes(sess), "rejected your staged changes to a.txt") {
		t.Fatalf("the model should be told: %q", notes(sess))
	}
}

// A rejection takes effect when it is made: a review stopped right after it
// (no more answers) has still dropped the change, and nothing was merged.
func TestRejectTakesEffectImmediately(t *testing.T) {
	captureReview(t)
	q := recordQuestions(t)
	sess, sb := secureSession(t, map[string]string{"a.txt": "a\n", "b.txt": "b\n"})
	sandboxRun(t, sb, "echo A > a.txt && echo B > b.txt")

	runReview(context.Background(), sess, answers("e", "r")) // decide each, reject a.txt, then the input ends

	items, _, _ := sb.Review()
	if len(items) != 1 || items[0].Title != "b.txt" {
		t.Fatalf("a.txt should be gone and b.txt still staged: %+v", items)
	}
	if readWS(sess, "a.txt") != "a\n" || readWS(sess, "b.txt") != "b\n" {
		t.Fatal("the workspace must be untouched")
	}
	for _, question := range q.asked {
		if strings.Contains(question, "workspace now") {
			t.Fatalf("no merge question without an accepted change, asked %q", q.asked)
		}
	}
}

// Accepting and rejecting in one review: the merge question names only the
// accepted changes.
func TestMergeQuestionCountsOnlyAccepted(t *testing.T) {
	captureReview(t)
	q := recordQuestions(t)
	sess, sb := secureSession(t, map[string]string{"a.txt": "a\n", "b.txt": "b\n", "c.txt": "c\n"})
	sandboxRun(t, sb, "echo A > a.txt && echo B > b.txt && echo C > c.txt")

	runReview(context.Background(), sess, answers("e", "y", "r", "r"))
	runMerge(context.Background(), sess, answers("m"))

	last := q.asked[len(q.asked)-1]
	if !strings.Contains(last, "Write the 1 accepted change(s) into your workspace") || strings.Contains(last, "reject") {
		t.Fatalf("merge question = %q", last)
	}
	if readWS(sess, "a.txt") != "A\n" || readWS(sess, "b.txt") != "b\n" || readWS(sess, "c.txt") != "c\n" {
		t.Fatal("only the accepted a.txt reaches the workspace")
	}
	if items, _, _ := sb.Review(); len(items) != 0 {
		t.Fatalf("nothing should stay staged: %+v", items)
	}
}

// After any answer only a small record is left: the list of staged changes
// and the diffs go, and one list says what was accepted, rejected, skipped
// and merged, with the merge's number.
func TestReviewLeavesOnlyTheOutcome(t *testing.T) {
	rs := captureReview(t)
	sess, sb := secureSession(t, map[string]string{"a.txt": "a\n", "b.txt": "b\n", "c.txt": "c\n"})
	sandboxRun(t, sb, "echo A > a.txt && echo B > b.txt && echo C > c.txt")

	runReview(context.Background(), sess, answers("e", "y", "r", "s"))
	if got := rowKinds(rs.left(t)); got != "rejected b.txt, accepted a.txt" {
		t.Fatalf("after the review = %s", got)
	}

	runMerge(context.Background(), sess, answers("m"))
	if got := rowKinds(rs.left(t)); got != "rejected b.txt, merged a.txt" {
		t.Fatalf("after the merge = %s", got)
	}
	last := rs.screen[len(rs.screen)-1]
	if len(last.Notes) != 1 || !strings.Contains(last.Notes[0], "merge #1") {
		t.Fatalf("the merge's note should be left: %+v", rs.screen)
	}
}

// A reject leaves its row, and an accept waits in the block that says
// /merge writes it.
func TestReviewOutcomeWithoutMerge(t *testing.T) {
	rs := captureReview(t)
	sess, sb := secureSession(t, map[string]string{"a.txt": "a\n"})
	sandboxRun(t, sb, "echo A > a.txt && echo n > n.txt")

	runReview(context.Background(), sess, answers("e", "r", "y"))

	if got := rowKinds(rs.left(t)); got != "rejected a.txt, accepted n.txt" {
		t.Fatalf("outcome = %s", got)
	}
	if notes := rs.screen[len(rs.screen)-1].Notes; len(notes) != 1 || !strings.Contains(notes[0], "/merge") {
		t.Fatalf("the note should say /merge writes the accepted change: %v", notes)
	}
}

// The conflict prompt of a /revert goes once answered; what is left says
// which files were restored and which kept.
func TestRevertConflictLeavesOnlyTheOutcome(t *testing.T) {
	rs := captureReview(t)
	sess, sb := secureSession(t, map[string]string{"a.txt": "a\n", "b.txt": "b\n"})
	sandboxRun(t, sb, "echo A > a.txt && echo B > b.txt")
	runReview(context.Background(), sess, answers("b"))
	runMerge(context.Background(), sess, answers("m"))
	writeRevertTestFile(t, filepath.Join(sess.Directory, "a.txt"), "mine\n")

	rs.shown, rs.screen = nil, nil
	secureRestore(sess, answers("k"), false)

	var asked bool
	for _, b := range rs.shown {
		asked = asked || (b.Title == "a.txt" && len(b.Diff) > 0)
	}
	if !asked {
		t.Fatal("the conflict should be shown while it is asked")
	}
	if got := rowKinds(rs.left(t)); got != "restored b.txt, kept a.txt" {
		t.Fatalf("outcome = %s", got)
	}
	if readWS(sess, "a.txt") != "mine\n" {
		t.Fatal("keeping mine must leave the user's file")
	}
}

// /discard leaves the list of what it threw away and nothing else.
func TestDiscardLeavesOnlyTheOutcome(t *testing.T) {
	rs := captureReview(t)
	sess, sb := secureSession(t, nil)
	sandboxRun(t, sb, "echo x > x.txt")

	runDiscard(sess, answers("d"))

	if got := rowKinds(rs.left(t)); got != "discarded x.txt" {
		t.Fatalf("outcome = %s", got)
	}
}

// /review only decides; it never asks to merge and never writes the
// workspace. Only /merge does.
func TestReviewNeverMerges(t *testing.T) {
	captureReview(t)
	q := recordQuestions(t)
	sess, sb := secureSession(t, map[string]string{"a.txt": "a\n"})
	sandboxRun(t, sb, "echo A > a.txt && echo new > sex.txt")

	runReview(context.Background(), sess, answers("e", "y", "y", "m", "m"))

	for _, question := range q.asked {
		if strings.Contains(question, "workspace now") {
			t.Fatalf("/review asked to merge: %q", q.asked)
		}
	}
	if readWS(sess, "a.txt") != "a\n" || readWS(sess, "sex.txt") != "<missing>" {
		t.Fatal("/review wrote the workspace")
	}

	runMerge(context.Background(), sess, answers("m"))
	if readWS(sess, "a.txt") != "A\n" || readWS(sess, "sex.txt") != "new\n" {
		t.Fatal("/merge should write both accepted changes")
	}
}

// Reviewing the same staged file again and again (accept, accept again,
// skip) leaves one block of accepted changes, not one per review; /merge
// replaces it with the merged row.
func TestRepeatedReviewsDoNotDuplicate(t *testing.T) {
	rs := captureReview(t)
	sess, sb := secureSession(t, nil)
	sandboxRun(t, sb, "echo hi > sex.txt")

	runReview(context.Background(), sess, answers("y"))
	runReview(context.Background(), sess, answers("y"))
	runReview(context.Background(), sess, answers("s"))

	if got := rowKinds(rs.left(t)); got != "accepted sex.txt" {
		t.Fatalf("after three reviews = %q, want one accepted row", got)
	}
	if len(rs.screen) != 1 {
		t.Fatalf("one block should be left: %+v", rs.screen)
	}

	var marked bool
	for _, b := range rs.shown {
		marked = marked || (b.Title == "sex.txt" && strings.Contains(b.Meta, "waiting for /merge"))
	}
	if !marked {
		t.Fatal("a re-review should show the file as already accepted")
	}

	runMerge(context.Background(), sess, answers("m"))
	if got := rowKinds(rs.left(t)); got != "merged sex.txt" {
		t.Fatalf("after /merge = %q", got)
	}
	if readWS(sess, "sex.txt") != "hi\n" {
		t.Fatal("the merge should write sex.txt")
	}
}

// An accept for a change that is no longer staged is dropped: the agent
// deleted its own new file, so /merge has nothing to write.
func TestAcceptedChangeThatVanishes(t *testing.T) {
	rs := captureReview(t)
	sess, sb := secureSession(t, nil)
	sandboxRun(t, sb, "echo hi > gone.txt")
	runReview(context.Background(), sess, answers("y"))

	sandboxRun(t, sb, "rm gone.txt")
	runReview(context.Background(), sess, answers())

	if got := rowKinds(rs.left(t)); got != "" {
		t.Fatalf("nothing is waiting for /merge any more: %q", got)
	}
	runMerge(context.Background(), sess, answers("m"))
	if readWS(sess, "gone.txt") != "<missing>" {
		t.Fatal("nothing should be merged")
	}
}

// The case from the screenshot: the agent made files after message #1, some
// merged, some still staged. /rewind to message #1 takes them out of the
// workspace and out of staging at once, before anything else is sent, so a
// /merge right after has nothing to write.
func TestSecureRewindDropsEverythingAtOnce(t *testing.T) {
	captureReview(t)
	sess, sb := secureSession(t, nil)
	sess.RunCount = 2

	run := func(message, command string) {
		t.Helper()
		if err := sb.SnapshotStaged(sess.TotalUserMessages + 1); err != nil {
			t.Fatal(err)
		}
		sess.AppendUser(message)
		sandboxRun(t, sb, command)
		sess.Messages = append(sess.Messages, harnessSession.Message{Role: "assistant", Content: "done"})
	}
	run("make two files", "echo 1 > sex.txt && echo 2 > sex2.txt")
	runReview(context.Background(), sess, answers("b"))
	runMerge(context.Background(), sess, answers("m"))
	run("make two more", "echo 3 > sex3.txt && echo 4 > sex4.txt")
	runReview(context.Background(), sess, answers("b")) // accepted, not merged

	stubPickRewind(t, 1)
	result := openRewind(sess, t.TempDir())

	for _, name := range []string{"sex.txt", "sex2.txt", "sex3.txt", "sex4.txt"} {
		if got := readWS(sess, name); got != "<missing>" {
			t.Fatalf("%s is still in the workspace after the rewind: %q", name, got)
		}
	}
	if items, _, _ := sb.Review(); len(items) != 0 {
		t.Fatalf("staging should be empty right after the rewind: %+v", items)
	}
	if len(sess.UserTurns()) != 0 || result.Input != "make two files" {
		t.Fatalf("history not rewound: turns=%d input=%q", len(sess.UserTurns()), result.Input)
	}
	notice := result.Messages[len(result.Messages)-1].Content
	if !strings.Contains(notice, "Put back: sex.txt, sex2.txt") || !strings.Contains(notice, "Staged changes are as they were") {
		t.Fatalf("notice = %q", notice)
	}

	runMerge(context.Background(), sess, answers("m", "m"))
	for _, name := range []string{"sex3.txt", "sex4.txt"} {
		if got := readWS(sess, name); got != "<missing>" {
			t.Fatalf("/merge after the rewind wrote %s", name)
		}
	}
}

// sentAfterResume loads the session from disk, as a resume after quitting
// does, and returns what the next request sends the model after the history.
func sentAfterResume(t *testing.T, uid string) string {
	t.Helper()
	saved, err := harnessSession.Load(uid)
	if err != nil {
		t.Fatalf("resume: %v", err)
	}
	var notes []string
	for _, m := range saved.ModelMessages() {
		if m.Kind == harnessSession.KindNote {
			notes = append(notes, m.Content)
		}
	}
	return strings.Join(notes, "\n")
}

// Quitting right after a review, a merge, a /revert or a /discard loses
// nothing: each note for the model is saved as it is made, so the first
// request after a resume tells the model what happened.
func TestNotesSurviveQuittingRightAfter(t *testing.T) {
	captureReview(t)
	sess, sb := secureSession(t, map[string]string{"a.txt": "a\n", "b.txt": "b\n"})
	sess.AppendUser("change both")
	sess.Messages = append(sess.Messages, harnessSession.Message{Role: "assistant", Content: "done"})
	sess.RunCount = 1 // the session is on disk once it has run
	sandboxRun(t, sb, "echo A > a.txt && echo B > b.txt")

	steps := []struct {
		name string
		do   func()
		want string
	}{
		{"reject", func() { runReview(context.Background(), sess, answers("e", "y", "r")) }, "rejected your staged changes to b.txt"},
		{"merge", func() { runMerge(context.Background(), sess, answers("m")) }, "merged into the user's files: a.txt"},
		{"revert", func() { secureRestore(sess, answers(), false) }, "undid merge #1"},
		{"discard", func() { runDiscard(sess, answers("d")) }, "discarded all of your staged changes"},
	}
	for _, step := range steps {
		step.do()
		if got := sentAfterResume(t, sess.UID); !strings.Contains(got, step.want) {
			t.Fatalf("after %s and a resume the model is not told %q; it gets:\n%s", step.name, step.want, got)
		}
	}
}

// A directory the agent put in place of a file is one item, so accepting
// it and merging writes it at once instead of asking about it again.
func TestDirectoryInPlaceOfAFileMergesAtOnce(t *testing.T) {
	sess, sb := secureSession(t, map[string]string{"f": "f\n"})
	sandboxRun(t, sb, "rm f && mkdir f")

	runReview(context.Background(), sess, answers("y"))
	runMerge(context.Background(), sess, answers("m"))

	if fi, err := os.Lstat(filepath.Join(sess.Directory, "f")); err != nil || !fi.IsDir() {
		t.Fatalf("f should be a directory after the merge: %v", err)
	}
	if items, _, err := sb.Review(); err != nil || len(items) != 0 {
		t.Fatalf("nothing should stay staged: %+v %v", items, err)
	}
}
