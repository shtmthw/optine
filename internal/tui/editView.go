package tui

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/shtmthw/optine/internal/harnessTools"
)

// File views for successful edit_file and write_file calls.
//
// harnessTools writes deterministic EDIT_OK and WRITE_OK blocks and parses
// them back. The TUI renders a parsed block as a header top-left (file, dir,
// lines, bytes) over tinted panels: an edit shows old and new side by side,
// stacked below 100 columns; a written file shows one green panel numbered
// from line 1. Long files show every row; vertical overflow uses the normal
// scroll.

// renderFileHeader renders "file  meta" top-left. Truncation happens on the
// plain text before styling: truncating styled output would count ANSI
// escapes as runes and could cut mid-sequence. The file name (most important)
// is preserved longest; the meta tail is shortened first.
func renderFileHeader(file, meta string, width int) string {
	if total := cellWidth(file) + 2 + cellWidth(meta); width > 0 && total > width {
		if spare := cellWidth(meta) - (total - width); spare >= 10 {
			meta = truncateCells(meta, spare)
		} else {
			meta = truncateCells(meta, 10)
			file = truncateCells(file, max(width-2-10, 1))
		}
	}

	return fileNameStyle.Render(file) + "  " + accentItalicStyle.Render(meta)
}

// renderFileView stacks the file header, the panels and the harness's
// closing line, wrapped to width so long paths never pass the border.
func renderFileView(file, meta, panels, footer string, width int) string {
	if footer != "" {
		footer = renderPlainWrapped(footer, width, eventStyle, "", "")
	}

	return renderFileHeader(file, meta, width) + "\n" + panels + "\n" + footer
}

// renderEditInfo builds the structured edit view. Wide (>=100 cols) renders
// old/new side-by-side; narrower stacks old above new.
func renderEditInfo(info *harnessTools.EditResult, width int) string {
	meta := info.Dir + "  lines " + info.LinesRange + "  bytes " + strconv.Itoa(info.BytesBefore) + "->" + strconv.Itoa(info.BytesAfter)

	panels := ""
	if width >= 100 {
		panels = renderEditColumns(info, width)
	} else {
		panels = renderEditStacked(info, width)
	}

	return renderFileView(info.File, meta, panels, info.Footer, width)
}

func editTitles(info *harnessTools.EditResult) (old, new string) {
	return fmt.Sprintf("— OLD  lines %d-%d", info.StartLine, info.EndLine),
		fmt.Sprintf("+ NEW  from line %d (%d lines)", info.StartLine, info.NewCount)
}

func renderEditColumns(info *harnessTools.EditResult, width int) string {
	// One border cell separates the panels, which share the rest.
	colW := (width - 1) / 2
	if colW < 20 {
		return renderEditStacked(info, width)
	}

	lineNoW := editLineNumberWidth(info)
	oldRows := editPanelRows(info.OldText, info.StartLine, lineNoW, colW-2, true)
	newRows := editPanelRows(info.NewText, info.StartLine, lineNoW, colW-2, false)

	// Equal height so JoinHorizontal stays aligned.
	for len(oldRows) < len(newRows) {
		oldRows = append(oldRows, "")
	}
	for len(newRows) < len(oldRows) {
		newRows = append(newRows, "")
	}

	oldTitle, newTitle := editTitles(info)

	// Real panel borders instead of a manual text divider: one continuous
	// purple rail down the full column height, same color as the quote rail.
	newW := width - 1 - colW // the new side takes the odd cell
	left := columnDividerStyle.Render(lipgloss.JoinVertical(lipgloss.Left,
		oldTitleStyle.Width(colW).Render(oldTitle),
		oldPanelStyle.Width(colW).Render(strings.Join(oldRows, "\n")),
	))

	return lipgloss.JoinHorizontal(lipgloss.Top, left, lipgloss.JoinVertical(lipgloss.Left,
		newTitleStyle.Width(newW).Render(newTitle),
		newPanelStyle.Width(newW).Render(strings.Join(newRows, "\n")),
	))
}

func renderEditStacked(info *harnessTools.EditResult, width int) string {
	colW := max(width, 0)
	contentW := max(width-2, 0) // no constraint before the first WindowSizeMsg
	lineNoW := editLineNumberWidth(info)

	oldTitle, newTitle := editTitles(info)

	return renderTitledPanel(oldTitle, editPanelRows(info.OldText, info.StartLine, lineNoW, contentW, true), colW, oldTitleStyle, oldPanelStyle) + "\n" +
		renderTitledPanel(newTitle, editPanelRows(info.NewText, info.StartLine, lineNoW, contentW, false), colW, newTitleStyle, newPanelStyle)
}

// renderWriteInfo builds the single-column created-file view.
func renderWriteInfo(info *harnessTools.WriteResult, width int) string {
	meta := info.Dir + "  lines " + strconv.Itoa(info.Lines) + "  bytes " + strconv.Itoa(info.Bytes)

	lineNoW := len(strconv.Itoa(max(info.Lines, 1)))
	rows := writePanelRows(info.Text, lineNoW, max(width-2, 0))
	panel := renderTitledPanel(fmt.Sprintf("+ NEW FILE  %d lines", info.Lines), rows, max(width, 0), newTitleStyle, newPanelStyle)

	return renderFileView(info.File, meta, panel, info.Footer, width)
}

// renderTitledPanel stacks a styled title over a styled body. Width zero means
// the terminal size is not known yet: both parts stay unstyled so the content
// is not padded to a bogus width.
func renderTitledPanel(title string, rows []string, width int, titleStyle, bodyStyle lipgloss.Style) string {
	return renderPanel(title, width, titleStyle) + "\n" + renderPanel(strings.Join(rows, "\n"), width, bodyStyle)
}

func renderPanel(text string, width int, style lipgloss.Style) string {
	if width <= 0 {
		return text
	}
	return style.Width(width).Render(text)
}

// editLineNumberWidth is the gutter width shared by both edit layouts.
func editLineNumberWidth(info *harnessTools.EditResult) int {
	maxNew := max(info.StartLine+info.NewCount-1, info.StartLine)

	return len(strconv.Itoa(max(info.EndLine, maxNew)))
}

// editPanelRows numbers each text line and truncates to fit the panel.
// isOld=false with empty input means a pure deletion: show a placeholder.
func editPanelRows(text []string, startLine, lineNoW, contentW int, isOld bool) []string {
	empty := "(empty — block deleted)"
	if isOld {
		empty = ""
	}

	return panelRows(text, startLine, lineNoW, contentW, empty)
}

// writePanelRows numbers content lines from 1. Empty file shows a placeholder.
func writePanelRows(text []string, lineNoW, contentW int) []string {
	return panelRows(text, 1, lineNoW, contentW, "(empty file)")
}

// panelRows is the shared numbered-row builder for edit, write and read
// panels. An empty slice (or a single blank line) renders the caller's
// placeholder.
func panelRows(text []string, firstLine, lineNoW, contentW int, empty string) []string {
	if len(text) == 0 || (len(text) == 1 && strings.TrimSpace(text[0]) == "") {
		return []string{empty}
	}

	rows := make([]string, 0, len(text))
	for i, l := range text {
		l = strings.ReplaceAll(l, "\t", "  ")
		prefix := fmt.Sprintf("%*d │ ", lineNoW, firstLine+i)
		if contentW > 0 {
			l = truncateCells(l, max(contentW-cellWidth(prefix), 1))
		}
		rows = append(rows, prefix+l)
	}

	return rows
}
