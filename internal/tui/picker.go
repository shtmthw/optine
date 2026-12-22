package tui

import (
	"fmt"
	"strconv"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/shtmthw/optine/internal/harnessSession"
)

// The /model, /resume, /rewind and /effort commands share one interactive
// list: a searchable picker rendered as a centered box. pickerKind selects the
// labels and the row format; filtering, scrolling, keys and mouse handling are
// shared, so the commands cannot drift apart again.

type pickerKind int

const (
	pickerNone pickerKind = iota
	pickerModel
	pickerSession
	pickerRewind
	pickerEffort
	pickerOption // a short list of labelled options with its own header
)

// pickerTexts are each kind's header and search placeholder.
var pickerTexts = map[pickerKind][2]string{
	pickerModel:   {"Select a model (↑/↓, Enter, Esc, click):", "search a model by typing on your keyboard"},
	pickerSession: {"Select a session (↑/↓, Enter, Esc, click):", "search a session by typing on your keyboard"},
	pickerRewind:  {"Select a message to rewind to (↑/↓, Enter, Esc, click):", "search a message by typing on your keyboard"},
	pickerEffort:  {"Select an effort level (↑/↓, Enter, Esc, click):", "search a level by typing on your keyboard"},
	pickerOption:  {"Select an option (↑/↓, Enter, Esc, click):", "search an option by typing on your keyboard"},
}

// pickerOpenMsg opens the shared picker in the TUI.
type pickerOpenMsg struct {
	kind    pickerKind
	choices []string                  // pickerModel: model IDs; pickerEffort: levels
	metas   []harnessSession.Meta     // pickerSession: saved sessions
	turns   []harnessSession.UserTurn // pickerRewind: the user's messages
	labels  []string                  // pickerEffort, pickerOption: the row shown for each choice
	current string                    // pickerEffort, pickerOption: the choice marked <current>
	header  string                    // pickerOption: the header line
	result  chan string
}

// pickerRow is one picker entry.
type pickerRow struct {
	id     string // what selecting it sends back: model ID, session UID, message number or level
	text   string // what the row shows, without the <current> marker
	search string // lowered text the query is matched against
	meta   harnessSession.Meta
	turn   harnessSession.UserTurn
	label  string
}

// pickerState is the picker's whole state: every row, the rows matching the
// query, and where the list is.
type pickerState struct {
	kind    pickerKind
	header  string // replaces the kind's header when set
	all     []pickerRow
	rows    []pickerRow
	current string
	query   string
	cursor  int
	scroll  int
	// width is the box's inner width. It depends only on all the rows, so
	// it is worked out once when the picker opens.
	width  int
	result chan string
}

const (
	// rewindPreviewMax caps a /rewind row's message preview, in runes, so a
	// long message cannot widen the box past the screen.
	rewindPreviewMax = 60

	// pickerMaxRows is how many rows the box shows at most.
	pickerMaxRows = 10

	// pickerCurrentMark follows the row of the current /effort level.
	pickerCurrentMark = " <current>"
)

func (p pickerState) active() bool { return p.kind != pickerNone }

// isCurrent reports whether row is the one marked <current>.
func (p pickerState) isCurrent(row pickerRow) bool {
	return (p.kind == pickerEffort || p.kind == pickerOption) && p.current != "" && row.id == p.current
}

// openPicker resets the shared picker from an open message. Sessions are
// searched by their UID and models by their ID; messages and effort levels by
// the text their row shows.
func (m *Model) openPicker(msg pickerOpenMsg) {
	var all []pickerRow
	switch msg.kind {
	case pickerSession:
		for _, s := range msg.metas {
			// The model goes last: its length varies the most, so the
			// columns line up and it is what a narrow screen cuts.
			text := fmt.Sprintf("%s  %s  %4d msgs  %s", s.UID, s.UpdatedAt.Format("2006-01-02 15:04"), s.TotalUserMessages, s.Model)
			all = append(all, pickerRow{id: s.UID, text: text, search: strings.ToLower(s.UID), meta: s})
		}

	case pickerRewind:
		for _, t := range msg.turns {
			text := rewindRowText(t)
			all = append(all, pickerRow{id: strconv.Itoa(t.Number), text: text, search: strings.ToLower(text), turn: t})
		}

	case pickerEffort, pickerOption:
		for i, level := range msg.choices {
			label := rowAt(msg.labels, i)
			text := level
			if label != "" {
				text = label
			}
			search := text
			if level == msg.current {
				search += pickerCurrentMark
			}
			all = append(all, pickerRow{id: level, text: text, search: strings.ToLower(search), label: label})
		}

	default:
		for _, id := range msg.choices {
			all = append(all, pickerRow{id: id, text: id, search: strings.ToLower(id)})
		}
	}

	for i := range all {
		all[i].text = showControls(all[i].text)
	}

	m.picker = pickerState{kind: msg.kind, header: msg.header, all: all, rows: all, current: msg.current, result: msg.result}
	m.picker.width = m.picker.boxWidth()
	activePickerResult = msg.result

	m.input, m.cursor = "", 0

	if m.clicks != nil {
		m.clicks.pickerVisible = false
		m.clicks.pickerCount, m.clicks.pickerOffset, m.clicks.pickerTotal = 0, 0, 0
		m.clicks.pickerBoxLeft, m.clicks.pickerBoxWidth = 0, 0
	}

	m.cache.invalidate()
}

// boxWidth is the inner width the box needs for its header, its widest row
// and the search box. The search box has a fixed width: it reserves room for
// the placeholder and the worst-case "n/n" counter so the pinned row never
// wraps.
func (p pickerState) boxWidth() int {
	header, placeholder := p.texts()

	width := lipgloss.Width(header)
	for _, row := range p.all {
		text := row.text
		if p.isCurrent(row) {
			text += pickerCurrentMark
		}
		width = max(width, lipgloss.Width(pickerRowStyle.Render("  "+text)))
	}

	minContent := placeholder + "   " + fmt.Sprintf("%d/%d", len(p.all), len(p.all))

	return max(width, lipgloss.Width(minContent)+4)
}

// texts returns the picker's header and search placeholder.
func (p pickerState) texts() (header, placeholder string) {
	header, placeholder = pickerHeader(p.kind)
	if p.header != "" {
		header = p.header
	}

	return header, placeholder
}

// pickerHeader returns the header and search placeholder for kind; anything
// unknown reads as the model picker.
func pickerHeader(kind pickerKind) (header, placeholder string) {
	texts, ok := pickerTexts[kind]
	if !ok {
		texts = pickerTexts[pickerModel]
	}

	return texts[0], texts[1]
}

// updatePickerKey handles every key while the picker is open.
func (m Model) updatePickerKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	p := &m.picker
	last := len(p.rows) - 1

	switch msg.String() {
	// Letters always go to the search, so only arrows and ctrl keys move.
	case "up", "ctrl+p":
		p.cursor = max(p.cursor-1, 0)

	case "down", "ctrl+n":
		if p.cursor < last {
			p.cursor++
		}

	case "pgup", "pgdown":
		page := m.pageSize()
		if msg.String() == "pgup" {
			page = -page
		}
		p.cursor = clampInt(p.cursor+page, 0, last)
		p.scroll = clampInt(p.scroll+page, 0, m.pickerMaxScroll())

	case "enter":
		return m.submit()

	case "esc":
		if p.query != "" {
			m.setPickerQuery("")
		} else {
			m = m.cancelPicker()
		}
		return m, nil

	case "backspace", "ctrl+h", "ctrl+u", "ctrl+w":
		m.input, m.cursor = editLine(m.input, m.cursor, msg)
		m.setPickerQuery(m.input)
		return m, nil

	default:
		if len(msg.Runes) > 0 && !msg.Alt {
			m.input, m.cursor = insertText(m.input, m.cursor, msg.Runes)
			m.setPickerQuery(m.input)
		}
		return m, nil
	}

	m.ensurePickerCursorVisible()

	return m, nil
}

// updatePickerMouse handles wheel scrolling, hover and click selection.
func (m Model) updatePickerMouse(msg tea.MouseMsg) (tea.Model, tea.Cmd) {
	switch {
	case msg.Button == tea.MouseButtonWheelUp:
		m.scrollPicker(-wheelStep)

	case msg.Button == tea.MouseButtonWheelDown:
		m.scrollPicker(wheelStep)

	case msg.Action == tea.MouseActionMotion:
		if idx := pickerIndexAt(m.clicks, msg.X, msg.Y); idx >= 0 {
			m.picker.cursor = idx
		}

	case msg.Action == tea.MouseActionPress && msg.Button == tea.MouseButtonLeft:
		if idx := pickerIndexAt(m.clicks, msg.X, msg.Y); idx >= 0 {
			m.picker.cursor = idx
			m = m.selectPicker(idx)
		} else {
			m = m.cancelPicker()
		}
	}

	return m, nil
}

// setPickerQuery updates the search text, re-filters the rows and resets the
// list cursor and scroll.
func (m *Model) setPickerQuery(q string) {
	m.picker.query = q
	m.input = q
	m.cursor = runeLen(q)

	lower := strings.ToLower(q)
	m.picker.rows = make([]pickerRow, 0, len(m.picker.all))
	for _, row := range m.picker.all {
		if strings.Contains(row.search, lower) {
			m.picker.rows = append(m.picker.rows, row)
		}
	}

	m.picker.cursor = 0
	m.picker.scroll = 0
	m.ensurePickerCursorVisible()
}

// pickerMaxScroll returns the largest valid picker scroll for the current rows.
func (m Model) pickerMaxScroll() int {
	return max(len(m.picker.rows)-m.pickerVisibleCount(), 0)
}

// scrollPicker moves the list by delta rows, and the cursor with it once it
// would leave the screen: enter must never pick a row the user cannot see.
func (m *Model) scrollPicker(delta int) {
	p := &m.picker
	p.scroll = clampInt(p.scroll+delta, 0, m.pickerMaxScroll())
	p.cursor = clampInt(p.cursor, p.scroll, p.scroll+m.pickerVisibleCount()-1)
	p.cursor = clampInt(p.cursor, 0, max(len(p.rows)-1, 0))
}

// pickerLayout fits the box to the screen height: how many list rows it has
// room for, whether there is space left for blank rows around the header, and
// whether the search gets a border. The list is as tall as all the rows need,
// not just the matching ones, so the box keeps its size while filtering.
func (m Model) pickerLayout() (rows int, roomy, boxedSearch bool) {
	const (
		borders, header, search = 2, 1, 3
		blanks                  = 2
	)

	rows = clampInt(len(m.picker.all), 1, pickerMaxRows)
	if m.height <= 0 {
		return rows, true, true
	}

	room := m.height - borders - header - search
	if room < 2 {
		// A bare search line leaves two more rows for the list.
		return clampInt(room+2, 1, rows), false, false
	}

	return min(rows, room), room >= rows+blanks, true
}

// pickerVisibleCount returns how many picker rows are on screen, at least
// one.
func (m Model) pickerVisibleCount() int {
	rows, _, _ := m.pickerLayout()

	return max(min(rows, len(m.picker.rows)), 1)
}

// ensurePickerCursorVisible keeps the cursor inside the scrolled window.
func (m *Model) ensurePickerCursorVisible() {
	count := m.pickerVisibleCount()
	if m.picker.cursor < m.picker.scroll {
		m.picker.scroll = m.picker.cursor
	}
	if m.picker.cursor >= m.picker.scroll+count {
		m.picker.scroll = m.picker.cursor - count + 1
	}
	m.picker.scroll = clampInt(m.picker.scroll, 0, m.pickerMaxScroll())
}

// selectPicker closes the picker, sending the chosen row ("" if none). A
// selected model is also reflected in the status line immediately.
func (m *Model) selectPicker(index int) Model {
	selected := ""
	if index >= 0 && index < len(m.picker.rows) {
		selected = m.picker.rows[index].id
	}
	if m.picker.kind == pickerModel && selected != "" {
		m.modelName = selected
		m.cache.invalidate()
	}
	m.closePicker(selected)
	return *m
}

// cancelPicker closes the picker and sends an empty selection.
func (m *Model) cancelPicker() Model {
	m.closePicker("")
	return *m
}

// closePicker clears the picker state and delivers the selection without ever
// blocking Update.
func (m *Model) closePicker(selected string) {
	if m.picker.result != nil {
		select {
		case m.picker.result <- selected:
		default:
		}
	}

	m.picker = pickerState{}
	m.input, m.cursor = "", 0
	activePickerResult = nil
}

// pickerIndexAt maps a screen cell to a picker row index, or -1 if none.
func pickerIndexAt(c *clickTargets, x, y int) int {
	if c == nil || !c.pickerVisible {
		return -1
	}
	if c.pickerBoxWidth > 0 && (x < c.pickerBoxLeft || x >= c.pickerBoxLeft+c.pickerBoxWidth) {
		return -1
	}
	if y < c.pickerFirstRow || y >= c.pickerFirstRow+c.pickerCount {
		return -1
	}

	if idx := c.pickerOffset + (y - c.pickerFirstRow); idx < c.pickerTotal {
		return idx
	}

	return -1
}

// rewindRowText is a /rewind row: the message number, then the message on
// one line, cut to rewindPreviewMax runes.
func rewindRowText(turn harnessSession.UserTurn) string {
	preview := strings.Join(strings.Fields(turn.Content), " ")
	if preview == "" {
		preview = "(empty message)"
	}

	return fmt.Sprintf("#%d  %s", turn.Number, truncateCells(preview, rewindPreviewMax))
}

// rowAt returns rows[i], or the zero value when the slice is shorter.
func rowAt[T any](rows []T, i int) T {
	if i >= 0 && i < len(rows) {
		return rows[i]
	}

	var zero T
	return zero
}

// pickerCounter renders the position text shown at the right edge of the
// search box. An empty list shows 0/0 rather than a phantom selection.
func pickerCounter(cursor, total int) string {
	return fmt.Sprintf("%d/%d", clampInt(cursor+1, 0, total), total)
}

// pinPickerCounter pins the counter to the right edge of the search box's
// text area by padding the query.
func pinPickerCounter(content, counter string, width int) string {
	gap := max(width, 1) - lipgloss.Width(content) - lipgloss.Width(counter)
	if gap >= 1 {
		return content + strings.Repeat(" ", gap) + counter
	}

	return content + "   " + counter
}

// pickerView renders the shared picker as a box centered on the screen.
func (m Model) pickerView() string {
	c := m.clicks
	if c == nil {
		c = &clickTargets{}
		m.clicks = c
	}

	p := m.picker
	header, placeholder := p.texts()
	listRows, roomy, boxedSearch := m.pickerLayout()
	visibleCount := m.pickerVisibleCount()
	scroll := clampInt(p.scroll, 0, max(len(p.rows)-visibleCount, 0))

	innerWidth := p.width
	if innerWidth == 0 {
		innerWidth = p.boxWidth()
	}
	boxStyle := pickerBoxStyle
	if !roomy {
		boxStyle = boxStyle.PaddingTop(0)
	}
	if m.width > 0 {
		innerWidth = max(min(innerWidth, m.width-boxStyle.GetHorizontalFrameSize()), 1)
	}

	// The key hints after the title are secondary.
	title, keys := truncateCells(header, innerWidth), ""
	if i := strings.LastIndex(title, " ("); i > 0 {
		title, keys = title[:i], title[i:]
	}
	inner := []string{userStyle.Render(title) + hintStyle.Render(keys)}
	if roomy {
		inner = append(inner, "")
	}
	firstRow := len(inner)

	for i := scroll; i < min(scroll+visibleCount, len(p.rows)); i++ {
		inner = append(inner, renderPickerRow(p.rows[i].text, innerWidth, i == p.cursor, p.isCurrent(p.rows[i])))
	}
	if len(p.rows) == 0 {
		inner = append(inner, pickerRowStyle.Render(hintStyle.Render(truncateCells("no match", max(innerWidth-2, 1)))))
	}
	for len(inner) < firstRow+listRows {
		inner = append(inner, "")
	}

	counter := pickerCounter(p.cursor, len(p.rows))
	searchStyle, searchWidth := pickerSearchStyle, innerWidth-pickerSearchStyle.GetHorizontalFrameSize()
	if !boxedSearch {
		searchStyle, searchWidth = lipgloss.NewStyle(), innerWidth
	}
	room := max(searchWidth-len(counter)-1, 1)
	content := placeholderWithCursor(placeholder, room)
	if p.query != "" {
		content = inputWithCursor(p.query, m.cursor, room)
	}
	content = pinPickerCounter(content, hintStyle.Render(counter), searchWidth)
	inner = append(inner, strings.Split(searchStyle.Render(content), "\n")...)

	rendered := boxStyle.Render(strings.Join(inner, "\n"))
	box := strings.Split(rendered, "\n")
	boxWidth := lipgloss.Width(rendered)
	top := max((m.height-len(box))/2, 0)
	left := max((m.width-boxWidth)/2, 0)

	c.pickerVisible = true
	c.pickerFirstRow = top + boxStyle.GetBorderTopSize() + boxStyle.GetPaddingTop() + firstRow
	c.pickerCount = visibleCount
	c.pickerOffset = scroll
	c.pickerTotal = len(p.rows)
	c.pickerBoxLeft = left
	c.pickerBoxWidth = boxWidth

	out := make([]string, top, max(m.height, top+len(box)))
	for _, line := range box {
		out = append(out, strings.Repeat(" ", left)+line)
	}
	for len(out) < m.height {
		out = append(out, "")
	}

	return strings.Join(out, "\n")
}

// renderPickerRow draws one row, width cells wide: the selected one as a
// full-width bar like the command palette's, the current one with its mark.
func renderPickerRow(text string, width int, selected, current bool) string {
	mark := ""
	if current {
		mark = pickerCurrentMark
	}
	lead := "  "
	if selected {
		lead = "> "
	}
	// 2 is the row's padding.
	text = lead + truncateCells(text, max(width-2-len(lead)-len(mark), 1))

	if selected {
		return selectedStyle.Width(width).Render(text + mark)
	}

	return pickerRowStyle.Render(text + accentStyle.Render(mark))
}
