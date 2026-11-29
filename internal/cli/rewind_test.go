package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mattthew/optine/internal/harnessPermissions"
	"github.com/mattthew/optine/internal/harnessSession"
	"github.com/mattthew/optine/internal/harnessSnapshotter"
	"github.com/mattthew/optine/internal/tui"
)

// rewindFixture is a session in a temp working directory whose runs are
// recorded with real snapshots, the way AgentLoop numbers them.
type rewindFixture struct {
	t         *testing.T
	work      string
	configDir string
	store     string
	sess      *harnessSession.Session
}

func newRewindFixture(t *testing.T, useGit bool) *rewindFixture {
	t.Helper()
	if useGit && !harnessSnapshotter.GitAvailable() {
		t.Skip("git is not available")
	}

	f := &rewindFixture{t: t, work: t.TempDir(), configDir: t.TempDir()}
	f.sess = &harnessSession.Session{UID: "session-1", Directory: f.work, GitStatus: useGit}
	f.store = snapshotStore(f.sess, f.configDir)

	return f
}

func (f *rewindFixture) track(id string) {
	f.t.Helper()

	var err error
	if f.sess.GitStatus {
		err = harnessSnapshotter.GitTrack(f.work, f.store, id)
	} else {
		err = harnessSnapshotter.Track(f.work, f.store, id)
	}
	if err != nil {
		f.t.Fatalf("track %s: %v", id, err)
	}
}

// run records one user message whose run makes change to the working tree.
func (f *rewindFixture) run(message string, change func()) {
	f.t.Helper()

	n := f.sess.TotalUserMessages + 1
	f.track(fmt.Sprintf("%s-before-%d", f.sess.UID, n))
	f.sess.AppendUser(message)
	change()
	f.sess.Messages = append(f.sess.Messages, harnessSession.Message{Role: "assistant", Content: "done: " + message})
	f.track(fmt.Sprintf("%s-after-%d", f.sess.UID, n))
}

func (f *rewindFixture) write(name, content string) {
	writeRevertTestFile(f.t, filepath.Join(f.work, name), content)
}

func (f *rewindFixture) read(name string) string {
	data, err := os.ReadFile(filepath.Join(f.work, name))
	if err != nil {
		return "<missing>"
	}

	return string(data)
}

func (f *rewindFixture) contents() []string {
	var out []string
	for _, turn := range f.sess.UserTurns() {
		out = append(out, turn.Content)
	}

	return out
}

// Rewinding two of three messages puts the files back as they were before
// the second one, cuts the history there, and forgets the rewound snapshots
// so /revert afterwards targets the first run.
func TestRewindMessagesRestoresFilesAndHistory(t *testing.T) {
	for _, useGit := range []bool{false, true} {
		t.Run(fmt.Sprintf("git=%t", useGit), func(t *testing.T) {
			f := newRewindFixture(t, useGit)
			f.write("a.txt", "a0\n")

			f.run("one", func() { f.write("a.txt", "a1\n") })
			f.run("two", func() { f.write("a.txt", "a2\n"); f.write("b.txt", "b2\n") })
			f.run("three", func() { f.write("a.txt", "a3\n"); _ = os.Remove(filepath.Join(f.work, "b.txt")) })

			restored, _, err := rewindMessages(2, f.sess, f.work, f.configDir)
			if err != nil {
				t.Fatalf("rewindMessages: %v", err)
			}

			if want := []string{"a.txt", "b.txt"}; !slices.Equal(restored, want) {
				t.Fatalf("restored = %v, want %v", restored, want)
			}
			if f.read("a.txt") != "a1\n" || f.read("b.txt") != "<missing>" {
				t.Fatalf("files after rewind: a=%q b=%q, want the state before message 2", f.read("a.txt"), f.read("b.txt"))
			}

			if got := f.contents(); !slices.Equal(got, []string{"one"}) {
				t.Fatalf("user messages after rewind = %v, want [one]", got)
			}
			if len(f.sess.Messages) != 2 || f.sess.TotalUserMessages != 1 {
				t.Fatalf("history = %d messages, count %d; want 2 and 1", len(f.sess.Messages), f.sess.TotalUserMessages)
			}

			if pairs := harnessSnapshotter.CalculateSnapshotPairsFrom(f.store, f.sess.UID, useGit, 2); len(pairs) != 0 {
				t.Fatalf("rewound snapshots were kept: %+v", pairs)
			}

			restoreLatestRun(f.sess, f.configDir, false)
			if f.read("a.txt") != "a0\n" {
				t.Fatalf("/revert after the rewind: a=%q, want run 1 undone", f.read("a.txt"))
			}
		})
	}
}

// A user message that started no run (the notice /revert adds) still takes a
// number. Rewinding past it must not reach back into the run before it.
func TestRewindMessagesSkipsNumbersWithoutRuns(t *testing.T) {
	f := newRewindFixture(t, false)
	f.write("a.txt", "a0\n")

	f.run("one", func() { f.write("a.txt", "a1\n") })
	f.sess.AppendUser("User has:\nReverted: nothing\n") // message 2: no snapshots
	f.run("three", func() { f.write("a.txt", "a3\n") })

	if _, _, err := rewindMessages(2, f.sess, f.work, f.configDir); err != nil {
		t.Fatalf("rewindMessages: %v", err)
	}

	if f.read("a.txt") != "a1\n" {
		t.Fatalf("a.txt = %q, want run 1's change kept", f.read("a.txt"))
	}
	if got := f.contents(); !slices.Equal(got, []string{"one"}) {
		t.Fatalf("user messages after rewind = %v, want [one]", got)
	}
}

func TestRewindMessagesRejectsBadCounts(t *testing.T) {
	f := newRewindFixture(t, false)
	f.run("one", func() {})

	for _, n := range []int{0, -1, 2} {
		if _, _, err := rewindMessages(n, f.sess, f.work, f.configDir); err == nil {
			t.Fatalf("rewindMessages(%d) of 1 message should fail", n)
		}
	}
	if len(f.sess.UserTurns()) != 1 {
		t.Fatal("a rejected rewind changed the history")
	}
}

// stubPickRewind answers the /rewind picker with the message numbered pick
// (0 cancels) and records the rows it was offered.
func stubPickRewind(t *testing.T, pick int) *[]int {
	t.Helper()

	offered := new([]int)
	old := pickRewind
	pickRewind = func(turns []harnessSession.UserTurn) (harnessSession.UserTurn, bool) {
		*offered = (*offered)[:0]
		for _, turn := range turns {
			*offered = append(*offered, turn.Number)
		}
		for _, turn := range turns {
			if turn.Number == pick {
				return turn, true
			}
		}
		return harnessSession.UserTurn{}, false
	}
	t.Cleanup(func() { pickRewind = old })

	return offered
}

// Picking a message rewinds everything at once: the files, the history and
// the saved session; the conversation is redrawn up to it and its text
// handed back.
func TestOpenRewindAppliesAtOnce(t *testing.T) {
	freshAuth(t)
	f := newRewindFixture(t, false)
	f.write("a.txt", "a0\n")
	f.run("one", func() {})
	f.run("two", func() { f.write("a.txt", "a2\n") })
	f.run("three", func() { f.write("b.txt", "b3\n") })
	f.sess.RunCount = 3

	offered := stubPickRewind(t, 2)
	view := tui.TranscriptMessages(f.sess.TranscriptBefore(f.sess.UserTurns()[1].Index))

	result := openRewind(f.sess, f.configDir)

	if !slices.Equal(*offered, []int{3, 2, 1}) {
		t.Fatalf("offered %v, want newest first", *offered)
	}
	if result.Input != "two" {
		t.Fatalf("input = %q, want the picked message", result.Input)
	}
	if len(result.Messages) != len(view)+1 || !slices.Equal(result.Messages[:len(view)], view) {
		t.Fatalf("view = %+v, want the transcript before message 2 and a notice", result.Messages)
	}
	notice := result.Messages[len(view)]
	if notice.Role != "command" || !strings.Contains(notice.Content, "Put back: a.txt, b.txt") {
		t.Fatalf("notice = %+v, want the files put back", notice)
	}

	if len(f.sess.UserTurns()) != 1 || f.read("a.txt") != "a0\n" || f.read("b.txt") != "<missing>" {
		t.Fatalf("the rewind should apply at once: turns=%d a=%q b=%q", len(f.sess.UserTurns()), f.read("a.txt"), f.read("b.txt"))
	}
	saved, err := harnessSession.Load(f.sess.UID)
	if err != nil || len(saved.UserTurns()) != 1 {
		t.Fatalf("the saved session should be rewound too: %v", err)
	}

	// A second /rewind offers what is left.
	offered = stubPickRewind(t, 0)
	if result := openRewind(f.sess, f.configDir); result.Messages != nil {
		t.Fatalf("a cancelled /rewind redrew %+v", result)
	}
	if !slices.Equal(*offered, []int{1}) {
		t.Fatalf("offered %v, want [1]", *offered)
	}
}

func TestOpenRewindWithNothingToRewind(t *testing.T) {
	f := newRewindFixture(t, false)
	offered := stubPickRewind(t, 1)

	if result := openRewind(f.sess, f.configDir); result.Messages != nil {
		t.Fatalf("empty session = %+v, want nothing", result)
	}
	if len(*offered) != 0 {
		t.Fatalf("the picker opened with nothing to offer: %v", *offered)
	}
}

// Applying a rewind rewinds the files and saves the shortened history, so
// the session file agrees with the working tree.
func TestApplyRewindSavesShortenedHistory(t *testing.T) {
	freshAuth(t)

	f := newRewindFixture(t, false)
	f.write("a.txt", "a0\n")
	f.run("one", func() { f.write("a.txt", "a1\n") })
	f.run("two", func() { f.write("a.txt", "a2\n") })
	f.sess.RunCount = 2 // Commit skips sessions that never ran

	if _, _, err := applyRewind(f.sess, f.configDir, 2); err != nil {
		t.Fatalf("applyRewind: %v", err)
	}

	if f.read("a.txt") != "a1\n" {
		t.Fatalf("a.txt = %q, want the state before message 2", f.read("a.txt"))
	}

	saved, err := harnessSession.Load(f.sess.UID)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	var contents []string
	for _, turn := range saved.UserTurns() {
		contents = append(contents, turn.Content)
	}
	if !slices.Equal(contents, []string{"one"}) || saved.TotalUserMessages != 1 {
		t.Fatalf("saved messages = %v (count %d), want [one] and 1", contents, saved.TotalUserMessages)
	}
}

// compactedFixture is four runs with compaction #1 covering message 1 and
// compaction #2 covering messages 1-3.
func compactedFixture(t *testing.T) *rewindFixture {
	t.Helper()

	f := newRewindFixture(t, false)
	f.write("a.txt", "a0\n")
	for i, message := range []string{"one", "two", "three", "four"} {
		f.run(message, func() { f.write("a.txt", fmt.Sprintf("a%d\n", i+1)) })
	}
	f.sess.RunCount = 4 // Commit skips sessions that never ran
	f.sess.AddCompaction("summary of 1", 1)
	f.sess.AddCompaction("summary of 1-3", 3)

	return f
}

// The /rewind notice says which compactions the pick goes back past and what
// the model continues from, and says nothing when it keeps them all.
func TestOpenRewindNamesDroppedCompactions(t *testing.T) {
	freshAuth(t)
	cases := map[int]struct {
		want string
		kept int
	}{
		4: {"", 2},
		3: {"This goes back past compaction #2, so its summary is dropped and the model continues from compaction #1.", 1},
		1: {"This goes back past compactions #1-#2, so their summaries are dropped and the model sees the earlier messages in full.", 0},
	}

	for pick, tc := range cases {
		f := compactedFixture(t)
		stubPickRewind(t, pick)

		result := openRewind(f.sess, f.configDir)
		notice := result.Messages[len(result.Messages)-1].Content
		if tc.want == "" {
			if strings.Contains(notice, "compaction") {
				t.Fatalf("pick %d: notice mentions a compaction it keeps: %q", pick, notice)
			}
		} else if !strings.HasSuffix(notice, "\n"+tc.want) {
			t.Fatalf("pick %d: notice = %q, want it to end with %q", pick, notice, tc.want)
		}
		if len(f.sess.Compactions) != tc.kept {
			t.Fatalf("pick %d: %d compactions left, want %d", pick, len(f.sess.Compactions), tc.kept)
		}
	}
}

// Applying a rewind past the latest compaction drops it and saves the shorter
// list; the model is then sent what follows the compaction left, and never
// the rewound messages.
func TestApplyRewindMovesWhatTheModelIsSent(t *testing.T) {
	freshAuth(t)

	f := compactedFixture(t)

	if _, _, err := applyRewind(f.sess, f.configDir, 3); err != nil {
		t.Fatalf("applyRewind: %v", err)
	}

	var got []string
	for _, msg := range f.sess.ModelMessages() {
		got = append(got, msg.Content)
	}
	if want := []string{"two", "done: two"}; !slices.Equal(got, want) {
		t.Fatalf("the model is sent %q, want %q", got, want)
	}
	if prompt := f.sess.ModelSystemPrompt(); !strings.HasSuffix(prompt, "summary of 1") {
		t.Fatalf("system prompt = %q, want it to end with compaction #1's summary", prompt)
	}

	saved, err := harnessSession.Load(f.sess.UID)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if want := []harnessSession.Compaction{{Number: 1, Summary: "summary of 1", ThroughTurn: 1}}; !slices.Equal(saved.Compactions, want) {
		t.Fatalf("saved compactions = %+v, want %+v", saved.Compactions, want)
	}
	if f.read("a.txt") != "a2\n" {
		t.Fatalf("a.txt = %q, want the state before message 3", f.read("a.txt"))
	}

	// Going back past the last compaction sends the whole history again.
	if _, _, err := applyRewind(f.sess, f.configDir, 1); err != nil {
		t.Fatalf("second applyRewind: %v", err)
	}
	if f.sess.IsCompacted() || len(f.sess.ModelMessages()) != len(f.sess.Messages) {
		t.Fatalf("rewinding past every compaction left compactions=%+v", f.sess.Compactions)
	}
}

// /revert tells the model which files it put back. In a compacted session the
// note must still reach the model, and it must not count as one of the user's
// messages, so /rewind and snapshot numbering stay where they were.
func TestRevertNoteReachesACompactedModel(t *testing.T) {
	f := compactedFixture(t)
	before := len(f.sess.UserTurns())

	restoreLatestRun(f.sess, f.configDir, false)

	sent := f.sess.ModelMessages()
	note := sent[len(sent)-1]
	if note.Kind != harnessSession.KindNote || !strings.Contains(note.Content, "Reverted: a.txt") {
		t.Fatalf("the model is not told about the revert: %+v", note)
	}
	if len(f.sess.UserTurns()) != before || f.sess.TotalUserMessages != before {
		t.Fatalf("the note counted as a user message: turns=%d count=%d, want %d", len(f.sess.UserTurns()), f.sess.TotalUserMessages, before)
	}
}

func TestApplyRewindForgetsSavedToolOutput(t *testing.T) {
	freshAuth(t)

	f := newRewindFixture(t, false)
	f.write("a.txt", "a0\n")
	f.run("one", func() { f.write("a.txt", "a1\n") })
	f.run("two", func() { f.write("a.txt", "a2\n") })
	f.run("three", func() { f.write("a.txt", "a3\n") })
	f.sess.RunCount = 3

	dir := filepath.Join(harnessPermissions.SavedToolOutputRoot(), f.sess.UID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"m1-bash-1.txt", "m2-bash-2.txt", "m3-read_file-3.txt"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	if _, _, err := applyRewind(f.sess, f.configDir, 2); err != nil {
		t.Fatalf("applyRewind: %v", err)
	}

	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 || entries[0].Name() != "m1-bash-1.txt" {
		t.Fatalf("saved output after rewinding to message 2: %v %v, want only message 1's", entries, err)
	}
}

func TestOpenRewindRestoresAMessageThatWasCutDown(t *testing.T) {
	freshAuth(t)

	full := "please look at this log\n" + strings.Repeat("a long pasted line\n", 2000)
	saved := filepath.Join(t.TempDir(), "m1-message-1.txt")
	if err := os.WriteFile(saved, []byte(full), 0o600); err != nil {
		t.Fatal(err)
	}
	cut := "please look at this log\n[... this message was 38024 bytes in 2001 lines, too large for the context window; this shows its first 24 and last 19 bytes. The full message is saved at " + saved + ": read it with read_file and start_line/end_line, or grep it with bash, to see the rest ...]\na long pasted line\n"

	session := func() *harnessSession.Session {
		sess := &harnessSession.Session{UID: "s", Directory: t.TempDir()}
		sess.AppendUser(cut)
		sess.Messages = append(sess.Messages, harnessSession.Message{Role: "assistant", Content: "done"})
		sess.AppendUser("a short one")
		sess.Messages = append(sess.Messages, harnessSession.Message{Role: "assistant", Content: "done"})
		return sess
	}

	stubPickRewind(t, 1)
	if result := openRewind(session(), t.TempDir()); result.Input != full {
		t.Fatalf("prompt got %d bytes back, want the full %d", len(result.Input), len(full))
	}

	stubPickRewind(t, 2)
	if result := openRewind(session(), t.TempDir()); result.Input != "a short one" {
		t.Fatalf("an ordinary message came back as %q", result.Input)
	}
}
