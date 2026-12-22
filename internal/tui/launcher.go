package tui

import (
	"errors"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/shtmthw/optine/internal/slashCommands"
)

// The launcher is what optine shows before a session exists: a banner, then
// one small inline Bubble Tea program per question (the command prompt, a
// list pick, an API key). Each program leaves a one-line record of the
// answer behind, so the terminal reads like a transcript and anything the
// commands print in between stays visible.

// ErrNotInteractive is returned by the launcher widgets when the terminal
// cannot run them; callers fall back to plain line input.
var ErrNotInteractive = errors.New("terminal is not interactive")

// Banner renders the startup screen: the logo, the tagline and the commands
// available before a session starts. width <= 0 means unknown.
func Banner(width int, commands []slashCommands.Command) string {
	var b strings.Builder

	logoRoom := width
	if width > 0 {
		logoRoom = max(width-2, 1) // 2: the left margin
	}

	b.WriteString("\n")
	for _, line := range logoLines(logoRoom) {
		b.WriteString("  " + line + "\n")
	}
	b.WriteString("  " + taglineStyle.Render(tagline) + "\n\n")

	b.WriteString("  " + userStyle.Render("Get started") + "\n")

	nameWidth := 0
	for _, c := range commands {
		nameWidth = max(nameWidth, cellWidth(c.Name))
	}
	for _, c := range commands {
		b.WriteString(renderPaletteRow(c, nameWidth, width, false) + "\n")
	}

	b.WriteString("\n  " + hintStyle.Render("Type / to pick a command, or type it and press enter.") + "\n")

	return b.String()
}

// runInline runs one launcher widget to completion and returns its final
// state.
func runInline[T tea.Model](model T) (T, error) {
	final, err := tea.NewProgram(model).Run()
	if err != nil {
		var zero T
		return zero, err
	}

	m, _ := final.(T)
	return m, nil
}

// cancelledRecord is the line a cancelled launcher question leaves behind.
func cancelledRecord(label string) string {
	return launcherDoneStyle.Render("✗ "+label+" (cancelled)") + "\n"
}

// answeredRecord is the line an answered launcher question leaves behind.
func answeredRecord(label, answer string) string {
	return launcherCheckStyle.Render("✓ ") + userStyle.Render(label) + " " + launcherDoneStyle.Render(answer) + "\n"
}

// ---------------------------------------------------------------------------
// Command prompt
// ---------------------------------------------------------------------------

// commandPromptModel is the launcher's "> " line with the slash palette
// below it.
type commandPromptModel struct {
	input   string
	cursor  int
	palette commandPalette
	notice  string
	width   int
	height  int

	done bool // submitted; View shows the final record
	quit bool // ctrl+c or ctrl+d
}

func (m commandPromptModel) Init() tea.Cmd { return nil }

func (m commandPromptModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height

	case tea.KeyMsg:
		return m.updateKey(msg)
	}

	return m, nil
}

func (m commandPromptModel) updateKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	matches := m.palette.matches(m.input)

	switch msg.String() {
	case "ctrl+c", "ctrl+d":
		m.quit = true
		return m, tea.Quit

	case "up", "ctrl+p":
		m.palette.move(-1, len(matches))

	case "down", "ctrl+n":
		m.palette.move(1, len(matches))

	case "tab":
		if c, ok := m.palette.highlighted(m.input); ok {
			m.setInput(c.Name)
		}

	case "esc":
		switch {
		case len(matches) > 0:
			m.palette.hidden = true
		case m.input != "":
			m.setInput("")
		}

	case "enter":
		return m.submit()

	case "home", "ctrl+a":
		m.cursor = 0

	case "end", "ctrl+e":
		m.cursor = runeLen(m.input)

	default:
		before := m.input
		m.input, m.cursor = editLine(m.input, m.cursor, msg)
		if m.input != before {
			m.palette.reset()
			m.notice = ""
		}
	}

	return m, nil
}

func (m *commandPromptModel) setInput(s string) {
	m.input = s
	m.cursor = runeLen(s)
	m.palette.reset()
	m.notice = ""
}

func (m commandPromptModel) submit() (tea.Model, tea.Cmd) {
	if c, ok := m.palette.choice(m.input); ok {
		m.input = c.Name
	}

	line := strings.TrimSpace(m.input)
	switch {
	case line == "":
		return m, nil

	case !strings.HasPrefix(line, "/"):
		m.notice = "optine takes commands here: start a session with /local or /remote, or type / to see them all"
		return m, nil
	}

	m.input = line
	m.done = true

	return m, tea.Quit
}

func (m commandPromptModel) View() string {
	if m.done || m.quit {
		if m.input == "" {
			return ""
		}
		return promptStyle.Render("❯ ") + launcherDoneStyle.Render(m.input) + "\n"
	}

	var b strings.Builder

	b.WriteString(promptStyle.Render("❯ ") + inputWithCursor(m.input, m.cursor, m.width-2))

	if m.notice != "" {
		b.WriteString("\n" + noticeStyle.Render(truncateCells("  "+m.notice, max(m.width, 1))))
	}

	maxRows := paletteMaxRows
	if m.height > 0 {
		maxRows = min(maxRows, m.height-3)
	}

	suggestions := m.palette.render(m.input, m.width, maxRows)
	for _, line := range suggestions {
		b.WriteString("\n" + line)
	}

	// Without suggestions the frame still ends in a blank row. Bubble Tea's
	// inline renderer skips an unchanged last line and then erases below
	// it, which would wipe the prompt when the palette closes; a last line
	// that differs from the old frame avoids that.
	if len(suggestions) == 0 {
		b.WriteString("\n")
	}

	return b.String()
}

// PromptCommand shows the launcher prompt and returns the submitted command.
// ok is false when the user pressed ctrl+c or ctrl+d to leave.
func PromptCommand(commands []slashCommands.Command) (line string, ok bool, err error) {
	m, err := runInline(commandPromptModel{palette: commandPalette{commands: commands}})
	if err != nil || m.quit || !m.done {
		return "", false, err
	}

	return m.input, true, nil
}

// ---------------------------------------------------------------------------
// List picker
// ---------------------------------------------------------------------------

const selectMaxRows = 10

// selectModel is an inline, filterable single-choice list.
type selectModel struct {
	title   string
	all     []string
	choices []string
	query   string
	cursor  int
	scroll  int
	height  int
	width   int

	selected string
	done     bool
	canceled bool
}

func newSelectModel(title string, options []string) selectModel {
	return selectModel{
		title:   title,
		all:     append([]string(nil), options...),
		choices: append([]string(nil), options...),
	}
}

func (m selectModel) Init() tea.Cmd { return nil }

func (m selectModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		m.keepCursorVisible()

	case tea.KeyMsg:
		switch msg.String() {
		case "esc":
			if m.query != "" {
				m.setQuery("")
				return m, nil
			}
			m.canceled = true
			return m, tea.Quit

		case "ctrl+c":
			m.canceled = true
			return m, tea.Quit

		case "up", "ctrl+p":
			m.cursor = max(m.cursor-1, 0)
			m.keepCursorVisible()

		case "down", "ctrl+n":
			if m.cursor < len(m.choices)-1 {
				m.cursor++
			}
			m.keepCursorVisible()

		case "enter":
			if len(m.choices) == 0 {
				return m, nil
			}
			m.selected = m.choices[clampInt(m.cursor, 0, len(m.choices)-1)]
			m.done = true
			return m, tea.Quit

		case "backspace", "ctrl+h":
			if r := []rune(m.query); len(r) > 0 {
				m.setQuery(string(r[:len(r)-1]))
			}

		case "ctrl+u":
			m.setQuery("")

		default:
			if len(msg.Runes) > 0 && !msg.Alt {
				m.setQuery(m.query + string(promptSafe(msg.Runes)))
			}
		}
	}

	return m, nil
}

func (m *selectModel) setQuery(q string) {
	m.query = q

	lower := strings.ToLower(q)
	m.choices = make([]string, 0, len(m.all))
	for _, choice := range m.all {
		if strings.Contains(strings.ToLower(choice), lower) {
			m.choices = append(m.choices, choice)
		}
	}
	m.cursor = 0
	m.scroll = 0
}

func (m selectModel) visibleRows() int {
	rows := min(len(m.choices), selectMaxRows)
	if m.height > 0 {
		rows = min(rows, m.height-3)
	}

	return max(rows, 1)
}

func (m *selectModel) keepCursorVisible() {
	rows := m.visibleRows()
	if m.cursor < m.scroll {
		m.scroll = m.cursor
	}
	if m.cursor >= m.scroll+rows {
		m.scroll = m.cursor - rows + 1
	}
	m.scroll = clampInt(m.scroll, 0, max(0, len(m.choices)-rows))
}

func (m selectModel) View() string {
	if m.done {
		// Labels may carry a description after a column gap; the record
		// keeps only the choice itself.
		chosen, _, _ := strings.Cut(m.selected, "  ")
		return answeredRecord(m.title, strings.TrimSpace(chosen))
	}
	if m.canceled {
		return cancelledRecord(m.title)
	}

	var b strings.Builder

	b.WriteString(promptStyle.Render("? ") + userStyle.Render(m.title))
	if m.query != "" {
		b.WriteString("  " + launcherDoneStyle.Render("filter: "+m.query))
	}

	if len(m.choices) == 0 {
		b.WriteString("\n" + hintStyle.Render("  no match for "+m.query))
	}

	rows := m.visibleRows()
	for i := m.scroll; i < min(len(m.choices), m.scroll+rows); i++ {
		line := "  " + m.choices[i]
		if m.width > 0 {
			line = truncateCells(line, m.width)
		}
		if i == m.cursor {
			line = "❯ " + strings.TrimPrefix(line, "  ")
			if m.width > 0 {
				line += strings.Repeat(" ", max(0, m.width-cellWidth(line)))
			}
			line = paletteSelectedStyle.Render(line)
		}
		b.WriteString("\n" + line)
	}

	hint := "↑/↓ move · enter select · type to filter · esc cancel"
	if len(m.choices) > rows {
		hint = pickerCounter(m.cursor, len(m.choices)) + " · " + hint
	}
	hint = "  " + hint
	if m.width > 0 {
		hint = truncateCells(hint, m.width)
	}
	b.WriteString("\n" + hintStyle.Render(hint))

	return b.String()
}

// Select shows an inline list and returns the chosen option. ok is false
// when the user cancelled with esc or ctrl+c.
func Select(title string, options []string) (choice string, ok bool, err error) {
	if len(options) == 0 {
		return "", false, errors.New("nothing to choose from")
	}

	m, err := runInline(newSelectModel(title, options))
	if err != nil || !m.done {
		return "", false, err
	}

	return m.selected, true, nil
}

// ---------------------------------------------------------------------------
// Secret input
// ---------------------------------------------------------------------------

// secretModel reads one line without echoing it: each rune shows as a dot.
type secretModel struct {
	label    string
	value    []rune
	width    int
	done     bool
	canceled bool
}

func (m secretModel) Init() tea.Cmd { return nil }

func (m secretModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if size, ok := msg.(tea.WindowSizeMsg); ok {
		m.width = size.Width
	}
	key, ok := msg.(tea.KeyMsg)
	if !ok {
		return m, nil
	}

	switch key.String() {
	case "ctrl+c", "esc":
		m.canceled = true
		return m, tea.Quit

	case "enter":
		if strings.TrimSpace(string(m.value)) == "" {
			return m, nil
		}
		m.done = true
		return m, tea.Quit

	case "backspace", "ctrl+h":
		if len(m.value) > 0 {
			m.value = m.value[:len(m.value)-1]
		}

	case "ctrl+u":
		m.value = nil

	default:
		if len(key.Runes) > 0 && !key.Alt {
			m.value = append(m.value, promptSafe(key.Runes)...)
		}
	}

	return m, nil
}

func (m secretModel) View() string {
	switch {
	case m.done:
		return answeredRecord(m.label, strings.Repeat("•", min(len(m.value), 24)))
	case m.canceled:
		return cancelledRecord(m.label)
	}

	// API keys are longer than the row, so the dots stop where it ends and
	// the cursor stays on screen.
	dots := len(m.value)
	hint := "  input is hidden · paste with your terminal's paste shortcut · enter save · esc cancel"
	if m.width > 0 {
		dots = clampInt(dots, 0, max(m.width-cellWidth("? "+m.label+" "+cursorGlyph), 0))
		hint = truncateCells(hint, m.width)
	}

	return promptStyle.Render("? ") + userStyle.Render(m.label) + " " +
		strings.Repeat("•", dots) + cursorGlyph + "\n" + hintStyle.Render(hint)
}

// PromptSecret reads a line without echoing it, for API keys. ok is false
// when the user cancelled.
func PromptSecret(label string) (value string, ok bool, err error) {
	m, err := runInline(secretModel{label: label})
	if err != nil || !m.done {
		return "", false, err
	}

	return strings.TrimSpace(string(m.value)), true, nil
}
