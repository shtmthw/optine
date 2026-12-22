package tui

import (
	"strconv"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/shtmthw/optine/internal/slashCommands"
)

// commandPalette is the suggestion list shown while the user types a slash
// command. The agent interface and the launcher prompt share it; each keeps
// its own input line and asks the palette what to show and what Enter runs.
type commandPalette struct {
	commands []slashCommands.Command
	cursor   int
	// hidden is set by Esc and cleared by the next change to the input, so
	// the user can close the list without losing what they typed.
	hidden bool
}

// paletteMaxRows caps how many suggestions are on screen at once.
const paletteMaxRows = 8

const paletteHint = "↑/↓ select · tab complete · enter run · esc close"

// matches returns the suggestions for input, or nil when the palette is
// closed or nothing matches.
func (p commandPalette) matches(input string) []slashCommands.Command {
	if p.hidden || len(p.commands) == 0 {
		return nil
	}

	return slashCommands.Match(p.commands, input)
}

// reset reopens the palette at the top; call it whenever the input changes.
func (p *commandPalette) reset() {
	p.cursor = 0
	p.hidden = false
}

// move shifts the highlight by delta, wrapping around n suggestions.
func (p *commandPalette) move(delta, n int) {
	if n <= 0 {
		p.cursor = 0
		return
	}

	p.cursor = ((p.cursor+delta)%n + n) % n
}

// highlighted returns the suggestion under the cursor.
func (p commandPalette) highlighted(input string) (slashCommands.Command, bool) {
	matches := p.matches(input)
	if len(matches) == 0 {
		return slashCommands.Command{}, false
	}

	return matches[clampInt(p.cursor, 0, len(matches)-1)], true
}

// choice is the command Enter runs: the typed text when it already spells a
// command and the user has not moved the highlight, else the highlighted
// suggestion.
func (p commandPalette) choice(input string) (slashCommands.Command, bool) {
	if p.cursor == 0 {
		if c, ok := slashCommands.Lookup(p.commands, input); ok {
			return c, true
		}
	}

	return p.highlighted(input)
}

// window returns the suggestions for input and the [start, start+rows) slice
// of them that fits in maxRows, scrolled so the cursor stays visible.
func (p commandPalette) window(input string, maxRows int) (matches []slashCommands.Command, start, rows int) {
	matches = p.matches(input)

	rows = min(len(matches), paletteMaxRows, maxRows)
	if rows <= 0 {
		return matches, 0, 0
	}

	cursor := clampInt(p.cursor, 0, len(matches)-1)
	if cursor >= rows {
		start = cursor - rows + 1
	}

	return matches, start, rows
}

// render draws up to maxRows suggestions plus a key hint, each line at most
// width cells. It returns nil when there is nothing to suggest.
func (p commandPalette) render(input string, width, maxRows int) []string {
	matches, start, rows := p.window(input, maxRows)
	if rows == 0 {
		return nil
	}

	nameWidth := 0
	for _, c := range matches {
		nameWidth = max(nameWidth, cellWidth(c.Name))
	}

	cursor := clampInt(p.cursor, 0, len(matches)-1)
	lines := make([]string, 0, rows+1)

	for i := start; i < start+rows; i++ {
		lines = append(lines, renderPaletteRow(matches[i], nameWidth, width, i == cursor))
	}

	hint := "  " + paletteHint
	if len(matches) > rows {
		hint = "  " + strconv.Itoa(cursor+1) + "/" + strconv.Itoa(len(matches)) + " · " + paletteHint
	}
	if width > 0 {
		hint = truncateCells(hint, width)
	}
	lines = append(lines, hintStyle.Render(hint))

	return lines
}

// renderPaletteRow draws one "  /name   description" row. The selected row is
// a full-width highlight bar.
func renderPaletteRow(c slashCommands.Command, nameWidth, width int, selected bool) string {
	name, desc := "  "+padCells(c.Name, nameWidth), "   "+describe(c)
	if width > 0 {
		name = truncateCells(name, width)
		desc = truncateCells(desc, max(width-cellWidth(name), 0))
	}

	if selected {
		return paletteSelectedStyle.Render(padCells(name+desc, width))
	}

	return paletteNameStyle.Render(name) + paletteDescStyle.Render(desc)
}

// describe is a command's description followed by its aliases.
func describe(c slashCommands.Command) string {
	if len(c.Aliases) == 0 {
		return c.Description
	}

	return c.Description + " (" + strings.Join(c.Aliases, ", ") + ")"
}

// helpContent lists commands for the in-session /help message, one
// "name<TAB>description" line each.
func helpContent(commands []slashCommands.Command) string {
	lines := make([]string, 0, len(commands))
	for _, c := range commands {
		lines = append(lines, c.Name+"\t"+describe(c))
	}

	return strings.Join(lines, "\n")
}

// renderHelp draws a /help message as an aligned two-column list in the
// grey command box.
func renderHelp(content string, width int) string {
	rows := strings.Split(content, "\n")

	nameWidth := 0
	for _, row := range rows {
		name, _, _ := strings.Cut(row, "\t")
		nameWidth = max(nameWidth, cellWidth(name))
	}

	// Long descriptions wrap in their own column, if it is wide enough.
	const gap = "   "
	descWidth := width - 2 - nameWidth - len(gap) // 2: the box's padding
	name, desc := helpNameStyle, helpDescStyle
	if width <= 0 {
		name, desc = lipgloss.NewStyle(), lipgloss.NewStyle()
	}
	if descWidth < minWrapWidth {
		descWidth = 0
	}

	lines := make([]string, 0, len(rows)+2)
	for _, row := range rows {
		command, text, _ := strings.Cut(row, "\t")
		if command == "" {
			continue
		}
		for i, part := range wrapWords(text, descWidth) {
			if i > 0 {
				command = ""
			}
			lines = append(lines, name.Render(padCells(command, nameWidth))+desc.Render(gap+part))
		}
	}
	lines = append(lines, "", "type / to pick one")

	return renderCommandBox("/help", lines, width)
}

// renderCommandBox draws a slash command's output as a grey box, the same
// grey as bash blocks: the command as its title row, then what it printed.
func renderCommandBox(command string, lines []string, width int) string {
	return renderTitledPanel(command, lines, width, greyTitleStyle, greyBodyStyle)
}
