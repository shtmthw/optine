package tui

import (
	"fmt"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/mattthew/optine/internal/approval"
	"github.com/mattthew/optine/internal/slashCommands"
)

// renderReview draws b with its list folded to reviewRowsShown rows.
func renderReview(b *ReviewBlock, width int) string {
	rendered, _ := renderReviewAt(b, width, false)
	return rendered
}

// A prompt with its own buttons shows them, types them in the hint, and
// clicking one sends its key; the next default prompt shows y/a/n again.
func TestApprovalPromptOwnButtons(t *testing.T) {
	m := newTestModelAt(100, 30)
	m.busy = true
	secure := []approval.Choice{{Key: "y", Label: "[y] once"}, {Key: "s", Label: "[s] session"}, {Key: "a", Label: "[a] always"}, {Key: "n", Label: "[N] no"}}

	m, _ = update(m, approvalRequestedMsg{choices: secure})
	view := ansiSGR.ReplaceAllString(m.View(), "")
	if !strings.Contains(view, "[s] session") || !strings.Contains(view, "type y/s/a/n") {
		t.Fatalf("the prompt's own buttons should show:\n%s", view)
	}

	m.pendingApproval = false
	m, _ = update(m, approvalRequestedMsg{})
	view = ansiSGR.ReplaceAllString(m.View(), "")
	if strings.Contains(view, "[s] session") || !strings.Contains(view, "type y/a/n") {
		t.Fatalf("a default prompt should show y/a/n:\n%s", view)
	}
}

// The header shows Secure Mode and the staged count; /sandb swaps the palette.
func TestSecureHeaderAndCommands(t *testing.T) {
	m := newTestModelAt(160, 30)
	if strings.Contains(ansiSGR.ReplaceAllString(m.View(), ""), "secure") {
		t.Fatal("a new model is in Casual Mode")
	}

	m, _ = update(m, secureChangedMsg{staged: 3})
	if view := ansiSGR.ReplaceAllString(m.View(), ""); !strings.Contains(view, "secure · 3 staged") {
		t.Fatalf("header should show the staged count:\n%s", view)
	}

	m, _ = update(m, commandsChangedMsg{commands: slashCommands.ForMode(slashCommands.LocalSession, true)})
	if _, ok := slashCommands.Lookup(m.palette.commands, "/review"); !ok {
		t.Fatal("the palette should offer the Secure Mode commands")
	}
}

var sampleDiff = []string{"@@ -1,4 +1,4 @@", " one", "-mine", "+agent", " three", " four"}

func plainLines(s string) []string { return strings.Split(ansiSGR.ReplaceAllString(s, ""), "\n") }

func lineWith(t *testing.T, lines []string, parts ...string) string {
	t.Helper()
	for _, l := range lines {
		ok := true
		for _, p := range parts {
			ok = ok && strings.Contains(l, p)
		}
		if ok {
			return l
		}
	}
	t.Fatalf("no line holds %q in:\n%s", parts, strings.Join(lines, "\n"))
	return ""
}

// Wide screens put your file and the staged one side by side: unchanged
// lines face each other, the removed line faces the line replacing it, both
// numbered, red on the left and green on the right, never wider than the
// screen.
func TestReviewDiffSideBySide(t *testing.T) {
	out := renderReview(&ReviewBlock{Title: "f.txt", Meta: "1 of 2 · modified", Risk: "build script", Diff: sampleDiff}, 140)
	lines := plainLines(out)

	lineWith(t, lines, "f.txt", "1 of 2 · modified")
	lineWith(t, lines, "!! build script")
	lineWith(t, lines, "YOUR FILE NOW", "STAGED BY THE AGENT")
	lineWith(t, lines, "2 │ mine", "2 │ agent")
	lineWith(t, lines, "4 │ four", "4 │ four")
	if !strings.Contains(out, "48;5;52") || !strings.Contains(out, "48;5;22") {
		t.Fatal("removed lines should be red and added lines green")
	}
	for _, l := range strings.Split(out, "\n") {
		if w := lipgloss.Width(l); w > 140 {
			t.Fatalf("line is %d cells wide on a 140 cell screen: %q", w, l)
		}
	}
}

// Narrow screens stack the rows, removed before added, with both line
// numbers in the gutter.
func TestReviewDiffStacked(t *testing.T) {
	out := renderReview(&ReviewBlock{Title: "f.txt", Diff: sampleDiff}, 60)
	lines := plainLines(out)

	removed := lineWith(t, lines, "-mine")
	added := lineWith(t, lines, "+agent")
	if strings.Contains(removed, "agent") || strings.Contains(added, "mine") {
		t.Fatalf("narrow rows hold one side each:\n%s", strings.Join(lines, "\n"))
	}
	lineWith(t, lines, "3", "3", "three")
	for _, l := range strings.Split(out, "\n") {
		if w := lipgloss.Width(l); w > 60 {
			t.Fatalf("line is %d cells wide on a 60 cell screen: %q", w, l)
		}
	}
}

func TestReviewRowsHaveBadges(t *testing.T) {
	out := renderReview(&ReviewBlock{Title: "Secure Mode review", Rows: []ReviewRow{
		{Kind: "added", Text: " 1  new.sh", Risk: "executable bit changed"},
		{Kind: "deleted", Text: " 2  old.txt"},
		{Kind: "group", Text: " 3  node_modules/: 4 entries"},
		{Kind: "rejected", Text: "rej.txt"},
	}}, 120)
	lines := plainLines(out)

	lineWith(t, lines, "+ added", "new.sh", "!! executable bit changed")
	lineWith(t, lines, "- deleted", "old.txt")
	lineWith(t, lines, "≡ group", "node_modules/")
	lineWith(t, lines, "✗ rejected", "rej.txt")
}

// A review block splits the command's output: lines printed before it stay
// above it, lines after it go below it.
func TestReviewBlockKeepsOrder(t *testing.T) {
	m := newTestModelAt(120, 40)
	m.busy, m.commandRun, m.commandMsg = true, "/review", -1

	m, _ = update(m, logLineMsg{text: "before"})
	m, _ = update(m, reviewMsg{block: ReviewBlock{Title: "f.txt", Diff: sampleDiff}})
	m, _ = update(m, logLineMsg{text: "after"})

	if len(m.messages) != 3 || m.messages[0].Role != roleCommand || m.messages[1].Role != roleReview || m.messages[2].Role != roleCommand {
		t.Fatalf("messages = %+v", m.messages)
	}
	if !strings.Contains(m.messages[0].Content, "before") || !strings.Contains(m.messages[2].Content, "after") {
		t.Fatalf("lines landed in the wrong box: %+v", m.messages)
	}
}

// /review, /merge and /discard wait on the user, so they show no spinner;
// everything else still does.
func TestNoSpinnerWhileReviewing(t *testing.T) {
	m := newTestModelAt(120, 40)
	m.busy = true

	for cmd, want := range map[string]bool{"/review": false, "/merge": false, "/discard": false, "/compact": true, "": true} {
		m.commandRun = cmd
		if got := m.statusLine() != ""; got != want {
			t.Fatalf("%q: spinner shown = %v, want %v", cmd, got, want)
		}
	}

	m.commandRun, m.escArmed = "/review", true
	if !strings.Contains(m.statusLine(), escHint) {
		t.Fatal("the esc hint still shows while reviewing")
	}
}

// A prompt's own question is shown with its buttons.
func TestApprovalShowsQuestion(t *testing.T) {
	m := newTestModelAt(120, 30)
	m.busy = true
	m, _ = update(m, approvalRequestedMsg{question: "Accept or reject f.txt?", choices: []approval.Choice{{Key: "y", Label: "[y] accept"}, {Key: "r", Label: "[r] reject"}, {Key: "s", Label: "[s] skip"}}})

	lines := plainLines(m.View())
	lineWith(t, lines, "Accept or reject f.txt?")
	lineWith(t, lines, "type y/r/s")
	lineWith(t, lines, "[y] accept", "[r] reject", "[s] skip")
}

// A keyed block is replaced where it stands, and removing a key takes out
// every block with it, so a review can leave only its outcome.
func TestReviewBlocksUpdateAndRemove(t *testing.T) {
	m := newTestModelAt(120, 40)
	m.busy, m.commandRun, m.commandMsg = true, "/review", -1

	m, _ = update(m, reviewMsg{block: ReviewBlock{Key: "r-list", Title: "Secure Mode review", Rows: []ReviewRow{{Kind: "added", Text: "a.txt"}}}})
	m, _ = update(m, reviewMsg{block: ReviewBlock{Key: "r-item", Title: "a.txt", Diff: []string{"@@ -0,0 +1,1 @@", "+hi"}}})
	m, _ = update(m, reviewMsg{block: ReviewBlock{Key: "r-item", Title: "a.txt (details)"}})
	m, _ = update(m, removeReviewMsg{key: "r-item"})
	m, _ = update(m, reviewMsg{block: ReviewBlock{Key: "r", Rows: []ReviewRow{{Kind: "accepted", Text: "a.txt"}}}, replace: true})
	m, _ = update(m, reviewMsg{block: ReviewBlock{Key: "r", Rows: []ReviewRow{{Kind: "merged", Text: "a.txt"}}, Notes: []string{"merge #1 · /revert undoes it"}}, replace: true})
	m, _ = update(m, removeReviewMsg{key: "r-list"})

	if len(m.messages) != 1 || m.messages[0].Review.Key != "r" || m.messages[0].Review.Rows[0].Kind != "merged" {
		t.Fatalf("only the updated outcome should be left: %+v", m.messages)
	}
	lines := plainLines(m.View())
	lineWith(t, lines, "✓ merged", "a.txt")
	lineWith(t, lines, "merge #1 · /revert undoes it")
	for _, l := range lines {
		if strings.Contains(l, "Secure Mode review") || strings.Contains(l, "STAGED BY THE AGENT") {
			t.Fatalf("a removed block is still drawn: %q", l)
		}
	}
}

// A new file is one green panel, with no empty "your file" side, no
// position marker for a diff that starts at the top, and no newline note.
func TestNewFileIsOnePanel(t *testing.T) {
	out := renderReview(&ReviewBlock{Title: "test.txt", Meta: "1 of 1 · added", Diff: []string{"@@ -1,0 +1,2 @@", "+hi", "+there"}}, 140)
	lines := plainLines(out)

	lineWith(t, lines, "+ STAGED BY THE AGENT")
	lineWith(t, lines, "1 │ hi")
	for _, l := range lines {
		if strings.Contains(l, "YOUR FILE NOW") || strings.Contains(l, "⋯") {
			t.Fatalf("a new file needs no left side or position marker: %q", l)
		}
	}
	if strings.Contains(out, "48;5;52") {
		t.Fatal("nothing of a new file should be red")
	}
}

// A prompt with its own question has a blank row between the text and the
// buttons, no rule above it, and the buttons' hitbox is on the row they are
// drawn on, so a click lands on the button it is on.
func TestApprovalWindowAndHitbox(t *testing.T) {
	m := newTestModelAt(100, 30)
	m.busy = true
	m, _ = update(m, approvalRequestedMsg{question: "Accept or reject sex.txt?", choices: []approval.Choice{{Key: "y", Label: "[y] accept"}, {Key: "r", Label: "[r] reject"}, {Key: "s", Label: "[s] skip, decide later"}}})

	lines := plainLines(m.View())
	buttons := -1
	for i, l := range lines {
		if strings.Contains(l, "[r] reject") {
			buttons = i
		}
	}
	if buttons < 4 {
		t.Fatalf("buttons not drawn:\n%s", strings.Join(lines, "\n"))
	}
	if strings.TrimSpace(lines[buttons-1]) != "" || !strings.Contains(lines[buttons-2], "type y/r/s") {
		t.Fatalf("a blank row should part the text from the buttons:\n%s", strings.Join(lines[buttons-4:buttons+1], "\n"))
	}
	if !strings.Contains(lines[buttons-3], "Accept or reject sex.txt?") || strings.TrimSpace(lines[buttons-4]) != "" {
		t.Fatalf("a blank row then the question should sit above the hint:\n%s", strings.Join(lines, "\n"))
	}
	for _, l := range lines {
		if strings.Contains(l, "────") {
			t.Fatalf("the prompt has no rule: %q", l)
		}
	}

	if m.clicks.row != buttons {
		t.Fatalf("the buttons are drawn on row %d but clickable on row %d", buttons, m.clicks.row)
	}
	for i, want := range []string{"y", "r", "s"} {
		if got := optionAt(m.clicks, m.clicks.opts[i].start+1, buttons); got != want {
			t.Fatalf("clicking button %d answers %q, want %q", i, got, want)
		}
	}
}

// The review's list sits under a white rule across the whole screen.
func TestWindowRules(t *testing.T) {
	out := renderReview(&ReviewBlock{Rule: true, Title: "Secure Mode review", Meta: "1 staged change(s)", Rows: []ReviewRow{{Kind: "added", Text: "a.txt"}}}, 90)
	lines := strings.Split(out, "\n")
	plain := plainLines(out)
	if strings.Count(plain[0], "─") != 90 || !strings.Contains(plain[1], "Secure Mode review") || !strings.Contains(plain[1], "1 staged change(s)") {
		t.Fatalf("a white rule should sit right above the title:\n%s", strings.Join(plain, "\n"))
	}
	if !strings.Contains(lines[0], "38;5;255") {
		t.Fatalf("the review's rule should be white: %q", lines[0])
	}
}

func manyRows(n int) []ReviewRow {
	rows := make([]ReviewRow, n)
	for i := range rows {
		rows[i] = ReviewRow{Kind: "added", Text: fmt.Sprintf("file%02d.txt", i+1)}
	}
	return rows
}

// A list longer than eight rows shows eight and a "show more" row, which
// is on the line renderReviewAt reports; expanded it shows them all and
// "show fewer". Eight rows or fewer need no toggle.
func TestLongListsFold(t *testing.T) {
	b := &ReviewBlock{Rule: true, Title: "Secure Mode review", Meta: "12 staged change(s)", Rows: manyRows(12)}

	out, at := renderReviewAt(b, 100, false)
	lines := plainLines(out)
	lineWith(t, lines, "file08.txt")
	if strings.Contains(out, "file09.txt") {
		t.Fatal("a folded list shows only eight rows")
	}
	if at < 0 || !strings.Contains(lines[at], "▸ show 4 more") {
		t.Fatalf("the toggle should be on line %d:\n%s", at, strings.Join(lines, "\n"))
	}

	out, at = renderReviewAt(b, 100, true)
	lines = plainLines(out)
	lineWith(t, lines, "file12.txt")
	if at < 0 || !strings.Contains(lines[at], "▾ show fewer") {
		t.Fatalf("an expanded list ends in show fewer, line %d:\n%s", at, strings.Join(lines, "\n"))
	}

	if out, at := renderReviewAt(&ReviewBlock{Rows: manyRows(8)}, 100, false); at != -1 || strings.Contains(out, "show") {
		t.Fatalf("eight rows need no toggle: %d\n%s", at, out)
	}
}

// Clicking "show more" expands the list in place and "show fewer" folds it
// again, also while an approval prompt waits, without answering it.
func TestClickExpandsList(t *testing.T) {
	m := newTestModelAt(100, 40)
	m.busy, m.commandRun, m.commandMsg = true, "/review", -1
	m, _ = update(m, reviewMsg{block: ReviewBlock{Key: "list", Rule: true, Title: "Secure Mode review", Rows: manyRows(12)}})
	m, _ = update(m, approvalRequestedMsg{question: "Accept or reject file01.txt?", choices: []approval.Choice{{Key: "y", Label: "[y] accept"}, {Key: "r", Label: "[r] reject"}}})

	rowOf := func(text string) int {
		t.Helper()
		for i, l := range plainLines(m.View()) {
			if strings.Contains(l, text) {
				return i
			}
		}
		t.Fatalf("%q is not on screen:\n%s", text, strings.Join(plainLines(m.View()), "\n"))
		return -1
	}
	click := func(y int) tea.Cmd {
		var cmd tea.Cmd
		m, cmd = update(m, tea.MouseMsg{X: 4, Y: y, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
		return cmd
	}

	if cmd := click(rowOf("▸ show 4 more")); cmd != nil || !m.pendingApproval {
		t.Fatal("expanding the list must not answer the prompt")
	}
	rowOf("file12.txt")
	click(rowOf("▾ show fewer"))
	if strings.Contains(m.View(), "file12.txt") {
		t.Fatal("show fewer should fold the list again")
	}

	click(rowOf("file03.txt")) // an ordinary row does nothing
	if m.messages[0].Expanded {
		t.Fatal("clicking a file row should not expand the list")
	}
}
