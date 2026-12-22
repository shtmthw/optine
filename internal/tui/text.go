package tui

import (
	"strings"
	"unicode"
	"unicode/utf8"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

// Small text helpers shared by every renderer. Keeping them in one file stops
// width and truncation rules from drifting between the chat view, markdown,
// tables and the diff panels.

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}

	return v
}

// cellWidth is how many terminal cells s takes. Chinese, Japanese and Korean
// letters and most emoji take two, so counting runes would overflow a row.
func cellWidth(s string) int {
	return ansi.StringWidth(s)
}

// cutCells truncates s to at most n cells without an ellipsis.
func cutCells(s string, n int) string {
	if cellWidth(s) <= n {
		return s
	}

	return ansi.Truncate(s, max(n, 0), "")
}

// truncateCells truncates s to n cells, ending it in an ellipsis when there
// is room for one.
func truncateCells(s string, n int) string {
	if n <= 1 {
		return cutCells(s, n)
	}
	if cellWidth(s) <= n {
		return s
	}

	return ansi.Truncate(s, n, "…")
}

// padCells pads s with spaces to n cells.
func padCells(s string, n int) string {
	return s + strings.Repeat(" ", max(0, n-cellWidth(s)))
}

// splitCells splits s after at most n cells, always taking at least one
// character so that callers breaking up a long word make progress.
func splitCells(s string, n int) (head, tail string) {
	if head = cutCells(s, n); head == "" {
		_, size := utf8.DecodeRuneInString(s)
		head = s[:size]
	}

	return head, s[len(head):]
}

// Text from outside optine can hold control characters, and drawn as they
// are they recolor, move or clear the screen. showControls and cleanOutput
// both make such text safe; neither touches newlines and tabs.

// showControls makes each control character visible as its symbol (␛, ␍).
// It is for files, diffs, replies and prompts, where hiding what is there
// would mislead. Windows line endings count as plain newlines.
func showControls(s string) string {
	if strings.IndexFunc(s, isControl) < 0 {
		return s
	}

	return strings.Map(func(r rune) rune {
		switch {
		case !isControl(r):
			return r
		case r < ' ':
			return '␀' + r
		case r == 0x7f:
			return '␡'
		}
		return utf8.RuneError
	}, strings.ReplaceAll(s, "\r\n", "\n"))
}

// cleanOutput removes what a command printed for the terminal's sake: colors
// and cursor movement go, and a line it redrew with carriage returns, such
// as a progress bar, keeps its last state.
func cleanOutput(s string) string {
	if strings.IndexFunc(s, isControl) < 0 {
		return s
	}

	lines := strings.Split(ansi.Strip(s), "\n")
	for i, line := range lines {
		line = strings.TrimRight(line, "\r")
		lines[i] = line[strings.LastIndex(line, "\r")+1:]
	}

	return strings.Map(func(r rune) rune {
		if isControl(r) {
			return -1
		}
		return r
	}, strings.Join(lines, "\n"))
}

// isControl reports a control character other than newline and tab.
func isControl(r rune) bool {
	return r != '\n' && r != '\t' && unicode.IsControl(r)
}

func runeLen(s string) int {
	return len([]rune(s))
}

// promptSafe makes typed or pasted text fit the single-row prompt by turning
// line breaks and tabs into spaces.
func promptSafe(runes []rune) []rune {
	out := make([]rune, len(runes))

	for i, r := range runes {
		if r == '\n' || r == '\r' || r == '\t' {
			r = ' '
		}
		out[i] = r
	}

	return out
}

func deleteLastWord(s string) string {
	s = strings.TrimRight(s, " ")

	if i := strings.LastIndex(s, " "); i >= 0 {
		return s[:i+1]
	}

	return ""
}

// editLine applies one editing key to a single-line input and returns the
// new text and cursor: left/right, backspace, delete, ctrl+w (delete the
// word before the cursor), ctrl+u (clear) and typed text. Other keys change
// nothing.
func editLine(input string, cursor int, msg tea.KeyMsg) (string, int) {
	runes := []rune(input)
	pos := clampInt(cursor, 0, len(runes))

	switch msg.String() {
	case "left":
		pos = max(pos-1, 0)

	case "right":
		pos = min(pos+1, len(runes))

	case "backspace", "ctrl+h":
		if pos > 0 {
			return string(runes[:pos-1]) + string(runes[pos:]), pos - 1
		}

	case "delete":
		if pos < len(runes) {
			return string(runes[:pos]) + string(runes[pos+1:]), pos
		}

	case "ctrl+w":
		before := deleteLastWord(string(runes[:pos]))
		return before + string(runes[pos:]), runeLen(before)

	case "ctrl+u":
		return "", 0

	default:
		if len(msg.Runes) > 0 && !msg.Alt {
			return insertText(input, pos, msg.Runes)
		}
	}

	return input, pos
}

// insertText inserts typed text at cursor, made prompt-safe, and returns the
// new text and cursor.
func insertText(input string, cursor int, typed []rune) (string, int) {
	runes := []rune(input)
	pos := clampInt(cursor, 0, len(runes))
	typed = promptSafe(typed)

	return string(runes[:pos]) + string(typed) + string(runes[pos:]), pos + len(typed)
}

// placeholderWithCursor draws the hint an empty input shows, with the cursor
// over its first character, cut to width cells. width <= 0 means no
// limit.
func placeholderWithCursor(text string, width int) string {
	if width > 0 {
		text = truncateCells(text, width)
	}
	if text == "" {
		return cursorGlyph
	}
	_, size := utf8.DecodeRuneInString(text)

	return cursorStyle.Render(text[:size]) + hintStyle.Render(text[size:])
}

// inputWithCursor draws input with a block cursor over the character it is
// on, or after the last one, windowed to width cells around the cursor so
// long input never wraps. width <= 0 means no limit.
func inputWithCursor(input string, cursor, width int) string {
	runes := []rune(input)
	cursor = clampInt(cursor, 0, len(runes))

	block, after := cursorGlyph, ""
	if cursor < len(runes) {
		block, after = cursorStyle.Render(string(runes[cursor])), string(runes[cursor+1:])
	}
	if width <= 0 {
		return string(runes[:cursor]) + block + after
	}

	// The text before the cursor gives way first, from its start.
	room := width - cellWidth(block)
	start, used := cursor, 0
	for start > 0 {
		w := cellWidth(string(runes[start-1]))
		if used+w > room {
			break
		}
		used += w
		start--
	}

	return string(runes[start:cursor]) + block + cutCells(after, room-used)
}
