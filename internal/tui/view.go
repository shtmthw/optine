package tui

import (
	"strconv"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/shtmthw/optine/internal/harnessTools"
)

// renderCache holds the width-dependent render of the header and messages.
// Spinner and approval lines are appended per frame; they change too often to
// cache and are only a few lines.
type renderCache struct {
	width        int
	messageCount int
	dirty        bool
	lines        []string
	expanders    map[int]int // history line -> message whose list it expands

	// messages keeps each message's own render, so a new message costs one
	// render instead of one for the whole conversation.
	messages []renderedMessage
}

// renderedMessage is the render of one message and everything it depends on.
type renderedMessage struct {
	message Message
	width   int
	open    *toolCall // the call still waiting for its result before it

	lines    []string // nil when the message is not shown
	next     *toolCall
	header   bool // a tool call, which a following result attaches to
	expander int  // line of the "show more" row, -1 for none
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
	visible := m.highlightSelection(m.visibleLines(len(palette)))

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

// highlightSelection draws the mouse selection in reverse video over the
// visible lines. It works on a copy: the lines may be the render cache's.
func (m Model) highlightSelection(visible []string) []string {
	if !m.selShown {
		return visible
	}

	out := make([]string, len(visible))
	for i, line := range visible {
		out[i] = line
		a, b, ok := m.selectionCols(m.clicks.historyStart + i)
		if !ok {
			continue
		}
		width := ansi.StringWidth(line)
		if a >= width {
			continue
		}
		b = min(b, width)
		out[i] = ansi.Cut(line, 0, a) + selectionStyle.Render(ansi.Strip(ansi.Cut(line, a, b))) + ansi.Cut(line, b, width)
	}

	return out
}

// historyLines returns the history in two parts: the header and messages,
// cached per width, and the rows rebuilt every frame after them (the status
// spinner and the approval prompt), so typing and spinner ticks never
// re-render or copy the whole conversation. opts are the approval buttons,
// if any, and optionsRow the line they start on in the joined history.
func (m Model) historyLines() (static, live []string, opts []approvalOption, optionsRow int) {
	cache := m.cache
	if cache == nil {
		cache = &renderCache{dirty: true}
	}

	if cache.dirty || cache.width != m.width || cache.messageCount != len(m.messages) {
		cache.rebuild(m)
	}

	static = cache.lines
	status := m.statusLine()

	// The static history ends with "\n\n". Its final split element is the
	// empty line that the first live line will occupy, so drop it; without
	// this, every spinner/approval frame gains a blank row.
	if status != "" || m.pendingApproval {
		static = static[:len(static)-1]
	}

	if status != "" {
		live = append(live, status, "")
	}

	if m.pendingApproval {
		approval, buttons, row := m.approvalLines()
		opts, optionsRow = buttons, len(static)+len(live)+row
		live = append(live, approval...)
	}

	return static, live, opts, optionsRow
}

// quietCommands show no spinner: they wait on the user's answers, and a
// "thinking..." row under a diff reads as if something else were running.
var quietCommands = map[string]bool{"/review": true, "/merge": true, "/discard": true}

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
	case (m.pendingApproval || quietCommands[m.commandRun]) && m.escArmed:
		return noticeStyle.Render(escHint)
	case m.pendingApproval || quietCommands[m.commandRun]:
		// The run waits on the user, not on a model.
		return ""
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
	static, live, opts, optionsRow := m.historyLines()
	total := len(static) + len(live)

	contentHeight := max(m.height-1-reserved, 1)
	maxScroll := max(total-contentHeight, 0)
	m.clicks.maxScroll = maxScroll

	end := total - clampInt(m.scroll, 0, maxScroll)
	start := max(end-contentHeight, 0)
	m.clicks.historyStart, m.clicks.historyRows = start, end-start

	// Only buttons on screen can be clicked.
	m.clicks.row = optionsRow - start
	m.clicks.opts = nil
	for _, opt := range opts {
		if line := optionsRow + opt.row; line >= start && line < end {
			m.clicks.opts = append(m.clicks.opts, opt)
		}
	}
	m.clicks.visible = len(m.clicks.opts) > 0

	split := len(static)
	switch {
	case end <= split:
		return static[start:end]
	case start >= split:
		return live[start-split : end-split]
	}

	return append(append(make([]string, 0, end-start), static[start:]...), live[:end-split]...)
}

// rebuild lays out the width-dependent part of the screen, rendering only
// the messages that changed since the last time.
func (c *renderCache) rebuild(m Model) {
	// Two blank rows of padding above the header bar and two below it.
	header := headerBar(m.width, m.provider, modelWithEffort(m.modelName, m.effort)+secureLabel(m.secureStaged), m.sessionUID, m.workdir)
	lines := []string{"", "", header, "", ""}

	c.expanders = map[int]int{}
	rendered := make([]renderedMessage, len(m.messages))

	// A tool call joins its directly following result into one block.
	var open *toolCall
	for i, message := range m.messages {
		if i < len(c.messages) && c.messages[i].message == message && c.messages[i].width == m.width && c.messages[i].open == open {
			rendered[i] = c.messages[i]
		} else {
			rendered[i] = m.renderCached(message, open)
		}

		r := rendered[i]
		open = r.next
		if r.lines == nil {
			continue
		}
		if r.expander >= 0 {
			c.expanders[len(lines)+r.expander] = i
		}
		lines = append(lines, r.lines...)
		if !r.header || i+1 == len(m.messages) || m.messages[i+1].Role != roleToolResult {
			lines = append(lines, "")
		}
	}

	c.lines = append(lines, "")
	c.messages = rendered
	c.width = m.width
	c.messageCount = len(m.messages)
	c.dirty = false
}

// renderCached renders one message for the cache. open is the tool call
// still waiting for its result.
func (m Model) renderCached(message Message, open *toolCall) renderedMessage {
	r := renderedMessage{message: message, width: m.width, open: open, next: open, expander: -1}

	var text string
	if message.Role == roleReview {
		text, r.expander = renderReviewAt(message.Review, m.width, message.Expanded)
	} else {
		text, r.next, r.header = m.renderHistoryMessage(message, open)
	}
	if text != "" {
		r.lines = strings.Split(text, "\n")
	}

	return r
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

// renderRule is a rule across the screen in style.
func renderRule(style lipgloss.Style, width int) string {
	if width <= 0 {
		width = 40 // the terminal size is not known yet
	}

	return style.Render(strings.Repeat("─", width))
}

// approvalLines renders the approval prompt under the conversation: the
// question, a blank row, and the clickable buttons, on more rows when they do
// not fit one. It returns where each button is for mouse hit-testing and the
// line the buttons start on.
func (m Model) approvalLines() (lines []string, opts []approvalOption, buttonsRow int) {
	choices := m.approvalButtons
	if len(choices) == 0 {
		choices = approvalChoices
	}

	keys := make([]string, 0, len(choices))
	rows := []string{windowPad}
	col := len(windowPad)
	for _, choice := range choices {
		keys = append(keys, strings.ToLower(choice.Key))

		style := selectedStyle
		if choice.Key == m.hovered {
			style = optionHoverStyle
		}
		label := choice.Label
		if m.width > 0 {
			label = truncateCells(label, max(m.width-len(windowPad)-2, 1)) // 2: the button's padding
		}
		button := style.Render(label)
		width := lipgloss.Width(button)

		if col > len(windowPad) {
			if m.width > 0 && col+len(buttonGap)+width > m.width {
				// A blank row keeps stacked buttons apart.
				rows = append(rows, "", windowPad)
				col = len(windowPad)
			} else {
				rows[len(rows)-1] += buttonGap
				col += len(buttonGap)
			}
		}

		rows[len(rows)-1] += button
		opts = append(opts, approvalOption{row: len(rows) - 1, start: col, end: col + width, answer: choice.Key})
		col += width
	}

	title, hint := showControls(m.approvalTitle), "type "+strings.Join(keys, "/")+", or click"
	if title == "" {
		title = "approval required"
		if m.width <= 0 || cellWidth(windowPad+title+" — "+hint) <= m.width {
			lines = append(lines, windowPad+approvalStyle.Render(title)+hintStyle.Render(" — "+hint))
			hint = ""
		}
	}
	if hint != "" {
		lines = append(lines, strings.Split(renderPlainWrapped(title, max(m.width-len(windowPad), 0), approvalStyle, windowPad, windowPad), "\n")...)
		if m.width > 0 {
			hint = truncateCells(hint, max(m.width-len(windowPad), 1))
		}
		lines = append(lines, windowPad+hintStyle.Render(hint))
	}

	lines = append(lines, "")
	buttonsRow = len(lines)

	return append(append(lines, rows...), ""), opts, buttonsRow
}

// renderPrompt draws the single-row "> input" prompt. The input is windowed
// around the cursor so "> " always starts at column 0. An empty prompt shows
// a faint text instead: how much was copied, how far the conversation is
// scrolled up, or the key hints. While an approval is pending it stays empty
// for the answer.
func (m Model) renderPrompt() string {
	prompt := promptStyle.Render(">") + " "
	room := 0 // no limit
	if m.width > 0 {
		room = max(m.width-2, 1)
	}

	below := 0
	if m.clicks != nil {
		below = clampInt(m.scroll, 0, m.clicks.maxScroll)
	}

	switch {
	case m.input != "" || m.pendingApproval:
		prompt += inputWithCursor(m.input, m.cursor, room)
	case m.copyNote != "":
		prompt += cursorGlyph + noticeStyle.Render(" "+m.copyNote)
	case below > 0:
		prompt += cursorGlyph + noticeStyle.Render(" ↓ "+strconv.Itoa(below)+" more below · pgdn to scroll down")
	default:
		prompt += placeholderWithCursor(promptPlaceholder, room)
	}

	if m.width > 0 {
		prompt = truncateCells(prompt, m.width)
	}

	return prompt
}
