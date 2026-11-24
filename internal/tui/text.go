package tui

import (
	"strings"

	tea "github.com/charmbracelet/bubbletea"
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

// cutRunes truncates s to at most n runes without an ellipsis.
func cutRunes(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}

	return s
}

// truncateRunes truncates s to n runes, replacing the last one with an
// ellipsis when there is room for it.
func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	if n <= 1 {
		return string(r[:n])
	}
	return string(r[:n-1]) + "…"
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

// inputWithCursor draws input with a block cursor, windowed to width cells
// around the cursor so long input never wraps. width <= 0 means no limit.
func inputWithCursor(input string, cursor, width int) string {
	runes := []rune(input)
	cursor = clampInt(cursor, 0, len(runes))
	body := []rune(string(runes[:cursor]) + cursorGlyph + string(runes[cursor:]))

	if width > 0 && len(body) > width {
		start := max(0, cursor+1-width)
		end := min(len(body), start+width)
		body = body[start:end]
	}

	return string(body)
}
