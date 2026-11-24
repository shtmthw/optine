package tui

import (
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/mattthew/optine/internal/harnessTools"
)

// renderCache holds the width-dependent render of the header and messages.
// Spinner and approval lines are appended per frame; they change too often to
// cache and are only a few lines.
type renderCache struct {
	width        int
	messageCount int
	dirty        bool
	lines        []string
}

func (c *renderCache) invalidate() {
	if c != nil {
		c.dirty = true
	}
}

func (m Model) View() string {
	if m.picker.active() {
		return m.pickerView()
	}

	palette := m.paletteLines()
	visible := m.visibleLines(len(palette))

	var out strings.Builder
	out.WriteString(strings.Join(visible, "\n"))

	// Lock the prompt to the bottom-left: pad with blank rows so it lands
	// on the last screen row at any resolution, with the command
	// suggestions (if any) directly above it.
	pad := m.height - 1 - len(palette) - len(visible)
	if pad > 0 {
		out.WriteString(strings.Repeat("\n", pad))
	}

	if len(palette) > 0 {
		m.clicks.paletteFirstRow = len(visible) + max(pad, 0)
		for _, line := range palette {
			out.WriteString("\n" + line)
		}
	}

	out.WriteString("\n" + m.renderPrompt())

	return out.String()
}

// historyLines returns the history in two parts: the header and messages,
// cached per width, and the rows rebuilt every frame after them (the status
// spinner and the approval prompt), so typing and spinner ticks never
// re-render or copy the whole conversation. optionsRow is the line of the
// approval buttons in the joined history, or -1.
func (m Model) historyLines() (static, live []string, optionsRow int) {
	cache := m.cache
	if cache == nil {
		cache = &renderCache{dirty: true}
	}

	if cache.dirty || cache.width != m.width || cache.messageCount != len(m.messages) {
		cache.rebuild(m)
	}

	static = cache.lines

	// The static history ends with "\n\n". Its final split element is the
	// empty line that the first live line will occupy, so drop it; without
	// this, every spinner/approval frame gains a blank row.
	if m.busy || m.pendingApproval || m.modelLoading {
		static = static[:len(static)-1]
	}

	if status := m.statusLine(); status != "" {
		live = append(live, status, "")
	}

	optionsRow = -1
	if m.pendingApproval {
		optionsRow = len(static) + len(live) + 1
		approval, opts := m.approvalLines()
		live = append(live, approval...)
		m.clicks.opts = opts
	}

	return static, live, optionsRow
}

// statusLine is the spinner row: loading a model, or a run in flight with
// its compaction, interrupt and Esc state. It is "" when nothing runs.
func (m Model) statusLine() string {
	frame := spinnerFrames[m.spinnerFrame]

	switch {
	case m.modelLoading:
		return noticeStyle.Render(frame + " loading " + m.loadingModel + "...")
	case !m.busy:
		return ""
	case m.interrupting:
		return noticeStyle.Render(frame + " " + interruptingText)
	}

	// Compaction shows in the loader's yellow so it stands out from an
	// ordinary thinking spinner.
	working := accentItalicStyle.Render(frame + " thinking...")
	if m.compacting {
		working = noticeStyle.Render(frame + " " + compactingText)
	}
	if m.escArmed {
		return working + "  " + noticeStyle.Render(escHint)
	}

	return working
}

// visibleLines picks the part of the history to show: the newest lines that
// fit above the prompt and the reserved rows of command suggestions, shifted
// up by the scroll offset. Only those lines are copied.
// It also records the scroll limit and whether the approval buttons are on
// screen, for the next Update.
func (m Model) visibleLines(reserved int) []string {
	static, live, optionsRow := m.historyLines()
	total := len(static) + len(live)

	contentHeight := max(m.height-1-reserved, 1)
	maxScroll := max(total-contentHeight, 0)
	m.clicks.maxScroll = maxScroll

	end := total - clampInt(m.scroll, 0, maxScroll)
	start := max(end-contentHeight, 0)

	m.clicks.visible = optionsRow >= start && optionsRow < end
	if m.clicks.visible {
		m.clicks.row = optionsRow - start
	}

	split := len(static)
	switch {
	case end <= split:
		return static[start:end]
	case start >= split:
		return live[start-split : end-split]
	}

	return append(append(make([]string, 0, end-start), static[start:]...), live[:end-split]...)
}

// rebuild renders the width-dependent part of the screen once.
func (c *renderCache) rebuild(m Model) {
	var b strings.Builder

	// Two blank rows of padding above the header bar and two below it.
	b.WriteString("\n\n")
	b.WriteString(headerBar(m.width, m.provider, modelWithEffort(m.modelName, m.effort), m.sessionUID, m.workdir))
	b.WriteString("\n\n\n")

	// A tool call joins its directly following result into one block.
	var open *toolCall
	for i, message := range m.messages {
		rendered, next, header := m.renderHistoryMessage(message, open)
		open = next
		if rendered == "" {
			continue
		}
		b.WriteString(rendered)

		if header && i+1 < len(m.messages) && m.messages[i+1].Role == roleToolResult {
			b.WriteString("\n")
		} else {
			b.WriteString("\n\n")
		}
	}

	c.lines = strings.Split(b.String(), "\n")
	c.width = m.width
	c.messageCount = len(m.messages)
	c.dirty = false
}

func (m Model) renderMessage(message Message) string {
	switch message.Role {
	case roleUser:
		return renderPlainWrapped(message.Content, m.width, userStyle, "> ", "  ")

	case roleAgent:
		return renderAgentContent(message.Content, m.width)

	case roleError:
		return renderPlainWrapped("error: "+message.Content, m.width, errorStyle, "", "")

	case roleEvent, roleToolResult:
		return renderEventContent(message.Content, m.width)

	case roleToolCall:
		return renderPlainWrapped(message.Content, m.width, eventStyle, "", "")

	case roleHelp:
		return renderHelp(message.Content, m.width)

	case roleCommand:
		title, body, _ := strings.Cut(message.Content, "\n")
		return renderCommandBox(title, strings.Split(body, "\n"), m.width)
	}

	return ""
}

// renderEventContent shows a file edit or a written file as its structured
// view, and any other event as faint text.
func renderEventContent(content string, width int) string {
	if info, ok := harnessTools.ParseEditResult(content); ok {
		return renderEditInfo(info, width)
	}
	if info, ok := harnessTools.ParseWriteResult(content); ok {
		return renderWriteInfo(info, width)
	}

	return renderPlainWrapped(content, width, eventStyle, "", "")
}

// paletteLines renders the command suggestions shown above the prompt and
// records where they are for mouse hit-testing. Short terminals keep at
// least one history row and the prompt visible.
func (m Model) paletteLines() []string {
	c := m.clicks
	if c != nil {
		c.paletteVisible = false
	}

	if !m.paletteShown() || m.height < 4 {
		return nil
	}

	// prompt row + hint row + one history row stay free.
	maxRows := m.height - 3
	lines := m.palette.render(m.input, m.width, maxRows)

	if c != nil && len(lines) > 0 {
		_, c.paletteStart, c.paletteRows = m.palette.window(m.input, maxRows)
		c.paletteVisible = true
	}

	return lines
}

// paletteIndexAt maps a screen row to a suggestion index, or -1 if none.
func paletteIndexAt(c *clickTargets, y int) int {
	if c == nil || !c.paletteVisible || y < c.paletteFirstRow || y >= c.paletteFirstRow+c.paletteRows {
		return -1
	}

	return c.paletteStart + (y - c.paletteFirstRow)
}

// approvalLines renders the approval prompt and its clickable buttons,
// returning each button's column range for mouse hit-testing.
func (m Model) approvalLines() ([]string, []approvalOption) {
	var buttons strings.Builder
	opts := make([]approvalOption, 0, len(approvalChoices))

	col := 0
	for i, choice := range approvalChoices {
		if i > 0 {
			buttons.WriteString(buttonGap)
			col += len(buttonGap)
		}

		style := selectedStyle
		if choice.answer == m.hovered {
			style = optionHoverStyle
		}

		button := style.Render(choice.label)
		width := lipgloss.Width(button)

		buttons.WriteString(button)
		opts = append(opts, approvalOption{start: col, end: col + width, answer: choice.answer})
		col += width
	}

	return []string{
		approvalStyle.Render("approval required — type y/a/n, or click:"),
		buttons.String(),
		"",
	}, opts
}

// renderPrompt draws the single-row "> input" prompt. The input is windowed
// around the cursor so "> " always starts at column 0. An empty prompt shows
// the key hints as a faint placeholder, except while an approval is pending,
// when the prompt takes the y/a/n answer.
func (m Model) renderPrompt() string {
	if m.input == "" && !m.pendingApproval {
		return renderPlaceholderPrompt(m.width)
	}

	prompt := "> " + inputWithCursor(m.input, m.cursor, m.width-2)
	if m.width > 0 {
		prompt = cutRunes(prompt, m.width)
	}

	return prompt
}

// renderPlaceholderPrompt draws "> " and the cursor followed by the faint
// placeholder, cut to fit the row.
func renderPlaceholderPrompt(width int) string {
	prompt := "> " + cursorGlyph
	if width <= 0 {
		return prompt + hintStyle.Render(promptPlaceholder)
	}

	room := width - runeLen(prompt)
	if room <= 0 {
		return cutRunes(prompt, width)
	}

	return prompt + hintStyle.Render(truncateRunes(promptPlaceholder, room))
}
