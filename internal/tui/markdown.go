package tui

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/charmbracelet/lipgloss"
)

// Markdown rendering for agent and plain messages, consumed by View in
// model.go.
//
// Two wrappers coexist on purpose: wrapWords is for plain text (user input
// echo, errors, plain events, footers) that must never interpret markdown,
// while wrapRuns/parseInline is for model text. Do not "simplify" one into
// the other.

// minWrapWidth disables message wrapping below this terminal width; the
// prompt already pins itself, and wrapping into <20 columns is unreadable.
const minWrapWidth = 20

// wrapWords word-wraps one paragraph (no newlines) to width cells. Overlong
// words (URLs) are hard-broken. Tabs are expanded first so width math holds.
func wrapWords(s string, width int) []string {
	s = strings.ReplaceAll(s, "\t", "  ")
	if width <= 0 || cellWidth(s) <= width {
		return []string{s}
	}
	// Indented text (a listing, JSON) keeps its indent on every line.
	if indent := leadingSpaces(s); indent > 0 && indent <= width/2 {
		pad := strings.Repeat(" ", indent)
		lines := wrapWords(s[indent:], width-indent)
		for i := range lines {
			lines[i] = pad + lines[i]
		}
		return lines
	}
	words := strings.Fields(s)
	if len(words) == 0 {
		return []string{""}
	}
	var lines []string
	cur := ""
	flush := func() {
		if cur != "" {
			lines = append(lines, cur)
			cur = ""
		}
	}
	for _, w := range words {
		for cellWidth(w) > width {
			flush()
			var head string
			head, w = splitCells(w, width)
			lines = append(lines, head)
		}
		if cur == "" {
			cur = w
		} else if cellWidth(cur)+1+cellWidth(w) <= width {
			cur += " " + w
		} else {
			flush()
			cur = w
		}
	}
	flush()
	return lines
}

// leadingSpaces counts the spaces s starts with.
func leadingSpaces(s string) int {
	return len(s) - len(strings.TrimLeft(s, " "))
}

// truncateLine caps one line (code fences, which must not reflow).
func truncateLine(s string, width int) string {
	s = strings.ReplaceAll(s, "\t", "  ")
	if width > 0 && cellWidth(s) > width {
		return truncateCells(s, width)
	}
	return s
}

// textRun is a visible-text segment with combined inline styles.
type textRun struct {
	text               string
	bold, italic, code bool
}

// styledWord is one word keeping its inline styles. A word that is glued
// touches the one before it in the source, as the "." of "`code`." does, so
// it is drawn without a space and never wraps away from it.
type styledWord struct {
	text string
	textRun
	glued bool
	run   int // index of the run the word came from
}

// parseInline splits one line into styled runs. Code spans win over emphasis
// and are never re-parsed; bold/italic inners are parsed recursively so
// `code` inside **bold** still renders as code. Unclosed markers stay
// literal. No escape handling.
func parseInline(s string) []textRun {
	var runs []textRun
	emit := func(t string, bold, italic, code bool) {
		if t != "" {
			runs = append(runs, textRun{t, bold, italic, code})
		}
	}
	emitRuns := func(inner []textRun, bold, italic bool) {
		for _, r := range inner {
			runs = append(runs, textRun{r.text, r.bold || bold, r.italic || italic, r.code})
		}
	}
	for len(s) > 0 {
		iTick, tickOK := -1, false
		if i := strings.Index(s, "`"); i >= 0 {
			if strings.Contains(s[i+1:], "`") {
				iTick, tickOK = i, true
			}
		}
		iBold, boldOK := -1, false
		if i := strings.Index(s, "**"); i >= 0 {
			if strings.Contains(s[i+2:], "**") {
				iBold, boldOK = i, true
			}
		}
		iStar, starOK := -1, false
		for i := strings.Index(s, "*"); i >= 0; {
			if !strings.HasPrefix(s[i:], "**") {
				if strings.Contains(s[i+1:], "*") {
					iStar, starOK = i, true
				}
				break
			}
			// a "**" opener is handled as bold, look past it
			next := strings.Index(s[i+2:], "*")
			if next < 0 {
				break
			}
			i += 2 + next
		}
		best, openLen, closeLen := -1, 0, 0
		kind := 0 // 1=code 2=bold 3=italic
		if tickOK && (best < 0 || iTick < best) {
			best, kind, openLen, closeLen = iTick, 1, 1, 1
		}
		if boldOK && (best < 0 || iBold < best) {
			best, kind, openLen, closeLen = iBold, 2, 2, 2
		}
		if starOK && (best < 0 || iStar < best) {
			best, kind, openLen, closeLen = iStar, 3, 1, 1
		}
		if best < 0 {
			emit(s, false, false, false)
			break
		}
		emit(s[:best], false, false, false)
		rest := s[best+openLen:]
		// find the matching closer for this opener kind
		closer := "*"
		if kind == 1 {
			closer = "`"
		} else if kind == 2 {
			closer = "**"
		}
		// for a lone "*", don't close on the "*" of a "**" pair
		closeIdx := -1
		if kind == 3 {
			for i := 0; i < len(rest); {
				j := strings.Index(rest[i:], "*")
				if j < 0 {
					break
				}
				j += i
				if strings.HasPrefix(rest[j:], "**") {
					i = j + 2
					continue
				}
				closeIdx = j
				break
			}
		} else {
			closeIdx = strings.Index(rest, closer)
		}
		if closeIdx < 0 { // closer vanished; treat opener literally
			emit(s[:best+openLen], false, false, false)
			s = rest
			continue
		}
		switch kind {
		case 1:
			emit(rest[:closeIdx], false, false, true)
		case 2:
			emitRuns(parseInline(rest[:closeIdx]), true, false)
		default:
			emitRuns(parseInline(rest[:closeIdx]), false, true)
		}
		s = rest[closeIdx+closeLen:]
	}
	return runs
}

// splitWords cuts runs into words, noting which ones touch.
func splitWords(runs []textRun) []styledWord {
	var words []styledWord
	touching := false // the text so far ends without a space
	for i, rn := range runs {
		for j, f := range strings.Fields(rn.text) {
			glued := j == 0 && touching && !startsWithSpace(rn.text)
			words = append(words, styledWord{text: f, textRun: rn, glued: glued, run: i})
			touching = true
		}
		if endsWithSpace(rn.text) {
			touching = false
		}
	}

	return words
}

func startsWithSpace(s string) bool {
	r, _ := utf8.DecodeRuneInString(s)
	return unicode.IsSpace(r)
}

func endsWithSpace(s string) bool {
	r, _ := utf8.DecodeLastRuneInString(s)
	return unicode.IsSpace(r)
}

// wrapRuns fills visual lines to width cells; words keep their styles,
// words that touch stay together, and overlong ones hard-break.
func wrapRuns(runs []textRun, width int) [][]styledWord {
	words := splitWords(runs)
	if len(words) == 0 {
		return nil
	}
	if width <= 0 {
		return [][]styledWord{words}
	}

	var lines [][]styledWord
	var cur []styledWord
	curLen := 0
	flush := func() {
		if len(cur) > 0 {
			lines = append(lines, cur)
			cur, curLen = nil, 0
		}
	}

	for start := 0; start < len(words); {
		// A group is a word and everything glued to it.
		end, groupLen := start+1, cellWidth(words[start].text)
		for end < len(words) && words[end].glued {
			groupLen += cellWidth(words[end].text)
			end++
		}
		group := words[start:end]
		start = end

		if curLen > 0 && curLen+1+groupLen > width {
			flush()
		}
		if groupLen <= width {
			if curLen > 0 {
				curLen++
			}
			cur, curLen = append(cur, group...), curLen+groupLen
			continue
		}

		// Too long for any line: fill lines piece by piece.
		for _, w := range group {
			for curLen+cellWidth(w.text) > width {
				if curLen > 0 && cutCells(w.text, width-curLen) == "" {
					flush() // not even one character fits here
					continue
				}
				piece := w
				piece.text, w.text = splitCells(w.text, width-curLen)
				cur, curLen = append(cur, piece), curLen+cellWidth(piece.text)
				w.glued = true
				flush()
			}
			if w.text != "" {
				cur, curLen = append(cur, w), curLen+cellWidth(w.text)
			}
		}
	}
	flush()

	return lines
}

// mergeInline returns the text style for a run: the line base look plus the
// inline flags. Code keeps its own fill on top of emphasis.
func mergeInline(base lipgloss.Style, rn textRun) lipgloss.Style {
	s := base
	if rn.bold {
		s = s.Bold(true)
	}
	if rn.italic {
		s = s.Italic(true)
	}
	if rn.code {
		s = s.Foreground(colorWhite).Background(colorGreyFill)
	}
	return s
}

// renderRunLine joins one visual line. A space inside a run takes its style,
// so a code span of several words is one block; a space between runs is
// plain, so the fill of a code span ends where the code does.
func renderRunLine(words []styledWord, base lipgloss.Style) string {
	var b strings.Builder
	for i, w := range words {
		text := w.text
		if i > 0 && !w.glued {
			if words[i-1].run == w.run {
				text = " " + text
			} else {
				b.WriteString(base.Render(" "))
			}
		}
		b.WriteString(mergeInline(base, w.textRun).Render(text))
	}
	return b.String()
}

// renderAgentContent lays out model text for the terminal width: prose is
// word-wrapped with **bold**, *italic* and `code` interpreted, "> " quotes
// get a purple rail, "# " headings go bold, list items hang behind their
// bullet, fenced code becomes a dark panel (never reflowed), GitHub-style
// tables become real columns, and runs of blank lines collapse to one.
func renderAgentContent(content string, width int) string {
	if width < minWrapWidth {
		return agentStyle.Render(content)
	}

	var out []string
	inFence := false
	fenceLang := ""
	var fenceLines []string
	blankRun := 0

	flushFence := func() {
		title := fenceLang
		if title == "" {
			title = "code"
		}
		out = append(out,
			codeBlockTitleStyle.Width(width).Render(title),
			codeBlockStyle.Width(width).Render(strings.Join(fenceLines, "\n")),
		)
		fenceLines = nil
	}

	for i, lines := 0, strings.Split(strings.Trim(content, "\n"), "\n"); i < len(lines); i++ {
		line := lines[i]
		trimmed := strings.TrimLeft(line, " \t")

		if !inFence {
			if table, next, ok := tryTableBlock(lines, i, width); ok {
				blankRun = 0
				out = append(out, table)
				i = next - 1
				continue
			}
		}

		if strings.HasPrefix(trimmed, "```") {
			if inFence {
				flushFence()
			} else {
				fenceLang = strings.TrimSpace(strings.TrimPrefix(trimmed, "```"))
				fenceLines = nil
			}
			inFence = !inFence
			blankRun = 0
			continue
		}

		if inFence {
			fenceLines = append(fenceLines, truncateLine(line, width-2))
			continue
		}

		if strings.TrimSpace(line) == "" {
			blankRun++
			if blankRun == 1 {
				out = append(out, "")
			}
			continue
		}
		blankRun = 0

		switch {
		case strings.HasPrefix(trimmed, ">"):
			out = appendWrapped(out, strings.TrimLeft(trimmed[1:], " "), width-2, accentStyle.Render("│ "), quoteTextBase)
		case headingPattern.MatchString(trimmed):
			out = appendWrapped(out, strings.TrimLeft(strings.TrimLeft(trimmed, "#"), " "), width, "", headingStyle)
		case rulePattern.MatchString(trimmed):
			out = append(out, renderRule(hintStyle, width))
		default:
			out = appendIndented(out, line, width)
		}
	}

	if inFence {
		flushFence() // unclosed fence still renders as a panel
	}

	return strings.Join(out, "\n")
}

var (
	headingPattern = regexp.MustCompile(`^#{1,6}\s+\S`)
	rulePattern    = regexp.MustCompile(`^(?:(?:-\s*){3,}|(?:\*\s*){3,}|(?:_\s*){3,})$`)
	listPattern    = regexp.MustCompile(`^(?:[-*+]|\d{1,9}[.)])\s+`)
)

// appendIndented adds a prose line or list item, keeping its indent. The
// bullet or number of a list item stands alone and wrapped lines hang behind
// it, so nested lists keep their shape.
func appendIndented(out []string, line string, width int) []string {
	line = strings.ReplaceAll(line, "\t", "  ")
	text := strings.TrimLeft(line, " ")
	// Deep nesting on a narrow screen gives up its indent before its text.
	indent := strings.Repeat(" ", min(leadingSpaces(line), width/3))

	marker := listPattern.FindString(text)
	if marker == "" {
		return appendWrapped(out, text, width-len(indent), indent, agentStyle)
	}

	text = text[len(marker):]
	if marker = strings.TrimSpace(marker); strings.Contains("-*+", marker) {
		marker = "•"
	}
	hang := indent + strings.Repeat(" ", cellWidth(marker)+1)

	first := len(out)
	out = appendWrapped(out, text, width-len(hang), hang, agentStyle)
	if first < len(out) {
		out[first] = indent + accentStyle.Render(marker) + " " + strings.TrimPrefix(out[first], hang)
	}

	return out
}

// appendWrapped adds markdown text to out as wrapped visual lines in base,
// each after prefix. Every <br> part wraps on its own, with no blank line
// between parts.
func appendWrapped(out []string, text string, width int, prefix string, base lipgloss.Style) []string {
	for _, part := range splitBreaks(text) {
		for _, wl := range wrapRuns(parseInline(part), width) {
			out = append(out, prefix+renderRunLine(wl, base))
		}
	}

	return out
}

// renderPlainWrapped wraps non-agent text (user input echo, errors, plain
// events) to width without any markdown interpretation. Wrapped continuation
// lines use restPrefix so they don't repeat quote-looking markers.
func renderPlainWrapped(content string, width int, style lipgloss.Style, firstPrefix, restPrefix string) string {
	if width < minWrapWidth {
		return style.Render(firstPrefix + content)
	}

	var out []string
	for _, line := range strings.Split(strings.Trim(content, "\n"), "\n") {
		if strings.TrimSpace(line) == "" {
			out = append(out, "")
			continue
		}
		prefix := firstPrefix
		for _, wl := range wrapWords(line, width-max(cellWidth(firstPrefix), cellWidth(restPrefix))) {
			out = append(out, style.Render(prefix+wl))
			prefix = restPrefix
		}
	}

	return strings.Join(out, "\n")
}
