package tui

import (
	"os"
	"regexp"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"
	"github.com/shtmthw/optine/internal/harnessSession"
)

// TestMain pins the color profile and background so ANSI output does not depend on whether
// the test process happens to have a TTY attached.
func TestMain(m *testing.M) {
	lipgloss.SetColorProfile(termenv.TrueColor)
	lipgloss.SetHasDarkBackground(true)
	os.Exit(m.Run())
}

// newTestModelAt returns a test model sized like a real terminal frame.
func newTestModelAt(width, height int) Model {
	m := newTestModel()
	m, _ = update(m, tea.WindowSizeMsg{Width: width, Height: height})
	return m
}

// modelWithMessages replaces the model's history, keeping the rest of its state.
func modelWithMessages(m Model, messages ...Message) Model {
	m.messages = append([]Message(nil), messages...)
	return m
}

func escapeANSI(s string) string {
	return strings.ReplaceAll(s, "\x1b", "\\e")
}

var ansiSGR = regexp.MustCompile(`\x1b\[[0-9;]*m`)

// plainText strips SGR styling so tests can assert on visible text while the
// package runs under a forced TrueColor profile.
func plainText(s string) string {
	return ansiSGR.ReplaceAllString(s, "")
}

// sampleMarkdown exercises every block construct the TUI renderer supports.
func sampleMarkdown() string {
	return strings.Join([]string{
		"# Heading with **bold**",
		"",
		"> a quote line with `code`",
		"> second quote line",
		"",
		"Paragraph with **bold**, *italic*, `inline code`, and a verylongwordthatmustbreakacrosscolumnsbecauseitislong.",
		"",
		"```go",
		"func main() {",
		"\tfmt.Println(\"hi\")",
		"}",
		"```",
		"",
		"| Name | Qty |",
		"| :--- | ---: |",
		"| apple | 3 |",
		"| pear | 12 |",
		"",
		"- list item one",
		"- list item two",
	}, "\n")
}

// approvalButtonRow returns the 0-based screen row of the first rendered
// approval button, or -1 when it is not on screen.
func approvalButtonRow(screen string) int {
	for i, line := range strings.Split(screen, "\n") {
		if strings.Contains(line, "[y] once") {
			return i
		}
	}
	return -1
}

// The picker keeps one slice of rows; these read the matching rows the way
// tests compare them.
func (p pickerState) choices() []string {
	out := make([]string, len(p.rows))
	for i, row := range p.rows {
		out[i] = row.id
	}
	return out
}

func (p pickerState) metas() []harnessSession.Meta {
	out := make([]harnessSession.Meta, len(p.rows))
	for i, row := range p.rows {
		out[i] = row.meta
	}
	return out
}

func (p pickerState) turns() []harnessSession.UserTurn {
	out := make([]harnessSession.UserTurn, len(p.rows))
	for i, row := range p.rows {
		out[i] = row.turn
	}
	return out
}

func (p pickerState) labels() []string {
	out := make([]string, len(p.rows))
	for i, row := range p.rows {
		out[i] = row.label
	}
	return out
}

// keyMsg is the key press named s, or s typed as text.
func keyMsg(s string) tea.KeyMsg {
	switch s {
	case "enter":
		return tea.KeyMsg{Type: tea.KeyEnter}
	case "esc":
		return tea.KeyMsg{Type: tea.KeyEsc}
	case "up":
		return tea.KeyMsg{Type: tea.KeyUp}
	case "down":
		return tea.KeyMsg{Type: tea.KeyDown}
	case "left":
		return tea.KeyMsg{Type: tea.KeyLeft}
	case "right":
		return tea.KeyMsg{Type: tea.KeyRight}
	case "tab":
		return tea.KeyMsg{Type: tea.KeyTab}
	case "backspace":
		return tea.KeyMsg{Type: tea.KeyBackspace}
	case "delete":
		return tea.KeyMsg{Type: tea.KeyDelete}
	case "pgup":
		return tea.KeyMsg{Type: tea.KeyPgUp}
	case "pgdown":
		return tea.KeyMsg{Type: tea.KeyPgDown}
	case "home":
		return tea.KeyMsg{Type: tea.KeyHome}
	case "end":
		return tea.KeyMsg{Type: tea.KeyEnd}
	case "ctrl+u":
		return tea.KeyMsg{Type: tea.KeyCtrlU}
	case "ctrl+w":
		return tea.KeyMsg{Type: tea.KeyCtrlW}
	case "ctrl+a":
		return tea.KeyMsg{Type: tea.KeyCtrlA}
	case "ctrl+e":
		return tea.KeyMsg{Type: tea.KeyCtrlE}
	case "ctrl+n":
		return tea.KeyMsg{Type: tea.KeyCtrlN}
	case "ctrl+p":
		return tea.KeyMsg{Type: tea.KeyCtrlP}
	}
	return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s)}
}

// drive feeds keys to any tea.Model, one rune at a time for plain text.
func drive(m tea.Model, keys ...string) tea.Model {
	for _, k := range keys {
		if msg := keyMsg(k); msg.Type == tea.KeyRunes {
			for _, r := range k {
				m, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
			}
			continue
		}
		m, _ = m.Update(keyMsg(k))
	}
	return m
}

func driveModel(m Model, keys ...string) Model {
	return drive(m, keys...).(Model)
}
