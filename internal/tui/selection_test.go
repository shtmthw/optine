package tui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/shtmthw/optine/internal/approval"
)

// catchCopies stands in for the clipboard.
func catchCopies(t *testing.T) *[]string {
	t.Helper()
	var copied []string
	old := copyText
	copyText = func(s string) error { copied = append(copied, s); return nil }
	t.Cleanup(func() { copyText = old })
	return &copied
}

// cellOf finds text on screen and returns its column and row.
func cellOf(t *testing.T, m Model, text string) (int, int) {
	t.Helper()
	for y, l := range plainLines(m.View()) {
		if x := strings.Index(l, text); x >= 0 {
			return len([]rune(l[:x])), y
		}
	}
	t.Fatalf("%q is not on screen:\n%s", text, strings.Join(plainLines(m.View()), "\n"))
	return 0, 0
}

func mouse(m Model, action tea.MouseAction, x, y int) (Model, tea.Cmd) {
	return update(m, tea.MouseMsg{X: x, Y: y, Action: action, Button: tea.MouseButtonLeft})
}

func drag(t *testing.T, m Model, x0, y0, x1, y1 int) (Model, tea.Cmd) {
	t.Helper()
	m, _ = mouse(m, tea.MouseActionPress, x0, y0)
	m, _ = mouse(m, tea.MouseActionMotion, x1, y1)
	return mouse(m, tea.MouseActionRelease, x1, y1)
}

func chatModel() Model {
	m := newTestModelAt(80, 24)
	return modelWithMessages(m,
		Message{Role: roleUser, Content: "say hello"},
		Message{Role: roleAgent, Content: "hello world from optine"},
	)
}

// Dragging over text highlights it, copies exactly it when the button is
// let go, and says so in the prompt row.
func TestDragCopiesSelection(t *testing.T) {
	copied := catchCopies(t)
	m := chatModel()
	x, y := cellOf(t, m, "hello world")

	m, _ = mouse(m, tea.MouseActionPress, x, y)
	m, _ = mouse(m, tea.MouseActionMotion, x+10, y)
	if !strings.Contains(m.View(), "\x1b[7mhello world") {
		t.Fatalf("the selection should be drawn in reverse video:\n%q", m.View())
	}
	m, cmd := mouse(m, tea.MouseActionRelease, x+10, y)

	if len(*copied) != 1 || (*copied)[0] != "hello world" {
		t.Fatalf("copied %q, want %q", *copied, "hello world")
	}
	if cmd == nil || !strings.Contains(m.renderPrompt(), "copied 11 characters") {
		t.Fatalf("the prompt row should say what was copied: %q", m.renderPrompt())
	}
	m, _ = update(m, copyExpiredMsg{seq: m.copySeq})
	if strings.Contains(m.renderPrompt(), "copied") {
		t.Fatal("the note should go away after a moment")
	}
}

// A drag across lines copies them joined by newlines, without the padding
// at line ends; dragging backwards copies the same text.
func TestDragAcrossLines(t *testing.T) {
	copied := catchCopies(t)
	m := chatModel()
	ux, uy := cellOf(t, m, "say hello")
	ax, ay := cellOf(t, m, "from optine")
	end := ax + len("from optine") - 1

	m, _ = drag(t, m, ux, uy, end, ay)
	drag(t, m, end, ay, ux, uy)

	if len(*copied) != 2 || (*copied)[0] != (*copied)[1] {
		t.Fatalf("forwards and backwards should copy the same: %q", *copied)
	}
	got := (*copied)[0]
	if !strings.HasPrefix(got, "say hello\n") || !strings.HasSuffix(got, "hello world from optine") {
		t.Fatalf("copied %q", got)
	}
	for _, line := range strings.Split(got, "\n") {
		if strings.HasSuffix(line, " ") {
			t.Fatalf("line ends in padding: %q", line)
		}
	}
}

// A click without a drag copies nothing and leaves nothing highlighted.
func TestClickCopiesNothing(t *testing.T) {
	copied := catchCopies(t)
	m := chatModel()
	x, y := cellOf(t, m, "hello world")

	m, _ = mouse(m, tea.MouseActionPress, x, y)
	m, _ = mouse(m, tea.MouseActionRelease, x, y)

	if len(*copied) != 0 || m.selShown || strings.Contains(m.View(), "\x1b[7mhello") {
		t.Fatalf("a click selected something: %q", *copied)
	}
}

// Buttons keep working: a press on an approval button answers it and starts
// no selection.
func TestSelectionLeavesButtonsWorking(t *testing.T) {
	copied := catchCopies(t)
	m := chatModel()
	m.busy = true
	m, _ = update(m, approvalRequestedMsg{question: "Accept or reject a.txt?", choices: []approval.Choice{{Key: "y", Label: "[y] accept"}, {Key: "r", Label: "[r] reject"}}})
	x, y := cellOf(t, m, "[r] reject")

	m, cmd := mouse(m, tea.MouseActionPress, x+1, y)
	if cmd == nil || m.pendingApproval || m.selecting {
		t.Fatal("pressing a button should answer the prompt, not select")
	}
	m, _ = mouse(m, tea.MouseActionRelease, x+1, y)
	if len(*copied) != 0 {
		t.Fatalf("a button press copied %q", *copied)
	}
}

// A key ends the selection; scrolling keeps it on its text.
func TestSelectionKeysAndScroll(t *testing.T) {
	copied := catchCopies(t)
	m := newTestModelAt(80, 12)
	var msgs []Message
	for i := 0; i < 10; i++ {
		msgs = append(msgs, Message{Role: roleAgent, Content: "line " + string(rune('a'+i))})
	}
	m = modelWithMessages(m, msgs...)

	x, y := cellOf(t, m, "line j")
	m, _ = drag(t, m, x, y, x+5, y)
	m, _ = update(m, tea.MouseMsg{Button: tea.MouseButtonWheelUp, Action: tea.MouseActionPress})
	if got := m.selectedText(); got != "line j" {
		t.Fatalf("after a scroll the selection is %q, want the same text", got)
	}

	m, _ = update(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("x")})
	if m.selShown || strings.Contains(m.View(), "\x1b[7mhello") {
		t.Fatal("a key should end the selection")
	}
	if len(*copied) != 1 {
		t.Fatalf("copies = %q", *copied)
	}
}
