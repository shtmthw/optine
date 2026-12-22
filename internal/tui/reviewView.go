package tui

import (
	"fmt"
	"log"
	"strconv"
	"strings"

	"github.com/charmbracelet/lipgloss"
)

// The Secure Mode review: each staged change is drawn the way the edit view
// draws an edit, as the file's header over red and green panels, here with
// your file as it is now on the left and the agent's staged version on the
// right, hunk by hunk with line numbers. Narrow screens stack the rows.

// ReviewBlock is one part of a review: a file's diff, a group's entries, the
// list of staged changes, or what a merge did. The harness fills it in; the
// interface only draws it.
type ReviewBlock struct {
	// Key names the block so UpdateReview can replace it and RemoveReview
	// take it out again; blocks may share one.
	Key   string
	Rule  bool     // a white rule above sets the block apart as a window
	Title string   // the file, the group or the list
	Meta  string   // beside the title, e.g. "2 of 5 · modified"
	Risk  string   // a warning shown in red, "" for none
	Notes []string // one-line facts: a mode change, a symlink target, a binary file
	// Diff is unified diff hunks: "@@ -a,b +c,d @@", " same", "-old", "+new".
	Diff        []string
	Left, Right string // the panel titles of Diff; empty uses the review's
	Rows        []ReviewRow
}

// ReviewRow is one line of a list; Kind picks its badge.
type ReviewRow struct {
	Kind string // added, modified, deleted, mode changed, group, merged, rejected, failed, kept, restored
	Text string
	Risk string
}

type (
	// reviewMsg adds a review block, or with replace updates the one with
	// the same Key in place.
	reviewMsg struct {
		block   ReviewBlock
		replace bool
	}
	// removeReviewMsg takes the blocks with key out of the conversation.
	removeReviewMsg struct{ key string }
)

// ShowReview adds b to the conversation. Without an interface it is printed.
func ShowReview(b ReviewBlock) {
	if activeProgram == nil {
		log.Print(b.plain())
		return
	}
	send(reviewMsg{block: b})
}

// UpdateReview replaces the block with b's Key where it stands, or adds b
// when there is none. A review's record of decisions grows this way.
func UpdateReview(b ReviewBlock) {
	if activeProgram == nil {
		log.Print(b.plain())
		return
	}
	send(reviewMsg{block: b, replace: true})
}

// RemoveReview takes the blocks with key out of the conversation: a diff
// once it is decided, the list of changes once the review ends.
func RemoveReview(key string) {
	if activeProgram != nil && key != "" {
		send(removeReviewMsg{key: key})
	}
}

const (
	reviewLeftTitle  = "YOUR FILE NOW"
	reviewRightTitle = "STAGED BY THE AGENT"
)

var (
	riskStyle      = lipgloss.NewStyle().Bold(true).Foreground(textRed)
	reviewNote     = lipgloss.NewStyle().Italic(true).Foreground(textSilver)
	contextCell    = lipgloss.NewStyle().Foreground(colorSilver).Background(colorCodeFill).Padding(0, 1)
	emptyCell      = lipgloss.NewStyle().Foreground(lipgloss.Color("241")).Background(lipgloss.Color("234")).Padding(0, 1)
	removedCell    = oldPanelStyle
	addedCell      = newPanelStyle
	hunkStyle      = lipgloss.NewStyle().Italic(true).Foreground(textLavender)
	listTitleStyle = panelTitleBase.Background(colorAccent)
	reviewDivider  = lipgloss.NewStyle().Foreground(colorAccent)

	badgeStyles = map[string]lipgloss.Style{
		"added":        lipgloss.NewStyle().Bold(true).Foreground(textGreen),
		"modified":     lipgloss.NewStyle().Bold(true).Foreground(textYellow),
		"deleted":      lipgloss.NewStyle().Bold(true).Foreground(textRed),
		"mode changed": lipgloss.NewStyle().Bold(true).Foreground(colorAccent),
		"group":        lipgloss.NewStyle().Bold(true).Foreground(textLavender),
		"merged":       lipgloss.NewStyle().Bold(true).Foreground(textGreen),
		"rejected":     lipgloss.NewStyle().Bold(true).Foreground(textRed),
		"failed":       lipgloss.NewStyle().Bold(true).Foreground(textYellow),
		"kept":         lipgloss.NewStyle().Bold(true).Foreground(textSilver),
		"restored":     lipgloss.NewStyle().Bold(true).Foreground(textLavender),
		"accepted":     lipgloss.NewStyle().Bold(true).Foreground(textGreen),
		"skipped":      lipgloss.NewStyle().Foreground(textMuted),
		"stale":        lipgloss.NewStyle().Bold(true).Foreground(textYellow),
		"discarded":    lipgloss.NewStyle().Bold(true).Foreground(textRed),
	}
	badgeText = map[string]string{
		"added": "+ added", "modified": "~ modified", "deleted": "- deleted", "mode changed": "± mode",
		"group": "≡ group", "merged": "✓ merged", "rejected": "✗ rejected", "failed": "! not merged",
		"kept": "• kept yours", "restored": "↺ restored", "accepted": "✓ accepted",
		"skipped": "· skipped", "stale": "! changed", "discarded": "✗ discarded",
	}
)

// badgeWidth fits the widest badge text.
const badgeWidth = 13

// reviewRowsShown is how many rows of a list show until it is expanded, so
// a long list of files cannot fill the screen.
const reviewRowsShown = 8

var expanderStyle = lipgloss.NewStyle().Foreground(textLavender).Underline(true)

// renderReviewAt draws b, its whole list when expanded. expander is the
// line of its clickable "show more" or "show fewer" row, -1 for none.
func renderReviewAt(b *ReviewBlock, width int, expanded bool) (rendered string, expander int) {
	expander = -1
	if b == nil {
		return "", expander
	}

	var parts []string
	if b.Rule {
		parts = append(parts, renderRule(reviewRuleStyle, width))
	}
	b = b.clean()
	switch {
	case b.Title != "" && len(b.Rows) > 0 && len(b.Diff) == 0:
		// A list (the staged changes, a merge's result) gets a title bar; a
		// file gets the file header the edit view uses.
		title := listTitleStyle.Render(b.Title)
		if room := width - lipgloss.Width(title) - 2; b.Meta != "" && (width <= 0 || room >= 10) {
			meta := b.Meta
			if width > 0 {
				meta = truncateCells(meta, room)
			}
			title += "  " + accentItalicStyle.Render(meta)
		}
		parts = append(parts, title)
	case b.Title != "":
		parts = append(parts, renderFileHeader(b.Title, b.Meta, width))
	}
	if b.Risk != "" {
		parts = append(parts, renderPlainWrapped("!! "+b.Risk, width, riskStyle, "", "   "))
	}
	// A file's notes (a mode change, a symlink) come before its diff; a
	// list's ("and 210 more") after its rows.
	isList := len(b.Rows) > 0 && len(b.Diff) == 0
	indent := ""
	if isList {
		indent = "  " // in line with the rows
	}
	var notes []string
	for _, n := range b.Notes {
		notes = append(notes, renderPlainWrapped(indent+"· "+n, width, reviewNote, "", indent+"  "))
	}
	if !isList {
		parts = append(parts, notes...)
	}
	if len(b.Diff) > 0 {
		rows := parseReviewDiff(b.Diff)
		left, right := b.Left, b.Right
		if left == "" {
			left = reviewLeftTitle
		}
		if right == "" {
			right = reviewRightTitle
		}
		oldSide, newSide := diffSides(rows)
		switch {
		case !oldSide:
			parts = append(parts, renderDiffSingle(rows, "+ "+right, newTitleStyle, false, width))
		case !newSide:
			parts = append(parts, renderDiffSingle(rows, "— "+left, oldTitleStyle, true, width))
		case width >= 100:
			parts = append(parts, renderDiffColumns(rows, left, right, width))
		default:
			parts = append(parts, renderDiffStacked(rows, left, right, width))
		}
	}
	if len(b.Rows) > 0 {
		before := 0
		if len(parts) > 0 {
			before = strings.Count(strings.Join(parts, "\n"), "\n") + 1
		}

		rows, toggle := b.Rows, ""
		switch {
		case len(rows) > reviewRowsShown && !expanded:
			toggle = fmt.Sprintf("▸ show %d more", len(rows)-reviewRowsShown)
			rows = rows[:reviewRowsShown]
		case len(rows) > reviewRowsShown:
			toggle = "▾ show fewer"
		}

		part := renderReviewRows(rows, width)
		if toggle != "" {
			part += "\n  " + expanderStyle.Render(toggle)
			expander = before + len(rows)
		}
		parts = append(parts, part)
	}
	if isList {
		parts = append(parts, notes...)
	}

	return strings.Join(parts, "\n"), expander
}

// clean returns b with its text made safe to draw; file names and contents
// are the agent's to choose.
func (b *ReviewBlock) clean() *ReviewBlock {
	c := *b
	c.Title, c.Meta, c.Risk = showControls(b.Title), showControls(b.Meta), showControls(b.Risk)
	c.Notes, c.Diff = make([]string, len(b.Notes)), make([]string, len(b.Diff))
	for i, n := range b.Notes {
		c.Notes[i] = showControls(n)
	}
	for i, l := range b.Diff {
		c.Diff[i] = showControls(l)
	}
	c.Rows = make([]ReviewRow, len(b.Rows))
	for i, r := range b.Rows {
		c.Rows[i] = ReviewRow{Kind: r.Kind, Text: showControls(r.Text), Risk: showControls(r.Risk)}
	}

	return &c
}

// diffRow is one row of a side-by-side diff: a line of your file, of the
// staged one, or both. A row with sep set is a hunk boundary.
type diffRow struct {
	sep              string
	oldNo, newNo     int // 0 when that side has no line on this row
	oldText, newText string
	oldKind, newKind byte // ' ' same, '-' removed, '+' added, 0 nothing
}

// parseReviewDiff pairs a unified diff into side-by-side rows: unchanged
// lines face each other, and a run of removed lines faces the run of added
// lines that replaces it.
func parseReviewDiff(lines []string) []diffRow {
	var rows []diffRow
	oldNo, newNo := 1, 1
	var dels, adds []string

	flush := func() {
		for i := 0; i < max(len(dels), len(adds)); i++ {
			var r diffRow
			if i < len(dels) {
				r.oldNo, r.oldText, r.oldKind = oldNo+i, dels[i], '-'
			}
			if i < len(adds) {
				r.newNo, r.newText, r.newKind = newNo+i, adds[i], '+'
			}
			rows = append(rows, r)
		}
		oldNo += len(dels)
		newNo += len(adds)
		dels, adds = nil, nil
	}

	first := true
	for _, l := range lines {
		switch {
		case strings.HasPrefix(l, "@@"):
			flush()
			var a, b int
			if _, err := fmt.Sscanf(l, "@@ -%d", &a); err == nil {
				oldNo = a
			}
			if i := strings.Index(l, " +"); i >= 0 {
				if _, err := fmt.Sscanf(l[i:], " +%d", &b); err == nil {
					newNo = b
				}
			}
			// A marker shows where a hunk starts, unless it is the first
			// one and starts at the top of both files.
			if !first || oldNo > 1 || newNo > 1 {
				rows = append(rows, diffRow{sep: fmt.Sprintf("⋯ line %d · line %d", max(oldNo, 1), max(newNo, 1))})
			}
			first = false
		case strings.HasPrefix(l, "-"):
			dels = append(dels, l[1:])
		case strings.HasPrefix(l, "+"):
			adds = append(adds, l[1:])
		case strings.HasPrefix(l, " "):
			flush()
			rows = append(rows, diffRow{oldNo: oldNo, newNo: newNo, oldText: l[1:], newText: l[1:], oldKind: ' ', newKind: ' '})
			oldNo++
			newNo++
		default:
			flush()
			rows = append(rows, diffRow{sep: l})
		}
	}
	flush()

	return rows
}

// diffSides reports whether the diff has lines of the left (your file) and
// of the right side. A new file has no left side, a deleted one no right.
func diffSides(rows []diffRow) (oldSide, newSide bool) {
	for _, r := range rows {
		oldSide = oldSide || r.oldKind != 0
		newSide = newSide || r.newKind != 0
	}

	return oldSide, newSide
}

// renderDiffSingle draws a one-sided diff, a whole new or deleted file, as
// one numbered panel across the screen.
func renderDiffSingle(rows []diffRow, title string, titleStyle lipgloss.Style, old bool, width int) string {
	w := max(width, 20)
	numW := diffNumberWidth(rows)

	out := []string{titleStyle.Width(w).Render(title)}
	for _, r := range rows {
		if r.sep != "" {
			out = append(out, hunkStyle.Render(truncateCells(r.sep, w)))
			continue
		}
		if old {
			out = append(out, diffCell(r.oldNo, r.oldText, r.oldKind, w, numW))
		} else {
			out = append(out, diffCell(r.newNo, r.newText, r.newKind, w, numW))
		}
	}

	return strings.Join(out, "\n")
}

func diffNumberWidth(rows []diffRow) int {
	n := 1
	for _, r := range rows {
		n = max(n, r.oldNo, r.newNo)
	}

	return len(strconv.Itoa(n))
}

func renderDiffColumns(rows []diffRow, left, right string, width int) string {
	oldW := (width - 1) / 2
	newW := width - 1 - oldW // the new side takes the odd cell
	numW := diffNumberWidth(rows)
	divider := reviewDivider.Render("│")

	out := []string{oldTitleStyle.Width(oldW).Render("— "+left) + divider + newTitleStyle.Width(newW).Render("+ "+right)}
	for _, r := range rows {
		if r.sep != "" {
			out = append(out, hunkStyle.Render(truncateCells(r.sep, width)))
			continue
		}
		out = append(out, diffCell(r.oldNo, r.oldText, r.oldKind, oldW, numW)+divider+diffCell(r.newNo, r.newText, r.newKind, newW, numW))
	}

	return strings.Join(out, "\n")
}

// renderDiffStacked is the narrow layout: one row per line, both line
// numbers in the gutter, removed lines red and added lines green.
func renderDiffStacked(rows []diffRow, left, right string, width int) string {
	w := max(width, 20)
	numW := diffNumberWidth(rows)

	titles := []string{oldTitleStyle.Render("— " + left), newTitleStyle.Render("+ " + right)}
	out := []string{strings.Join(titles, " ")}
	if lipgloss.Width(out[0]) > w {
		out = titles
	}
	line := func(oldNo, newNo int, text string, style lipgloss.Style) string {
		gutter := fmt.Sprintf("%*s %*s │ ", numW, numOrBlank(oldNo), numW, numOrBlank(newNo))
		text = gutter + strings.ReplaceAll(text, "\t", "  ")
		return style.Width(w).Render(truncateCells(text, max(w-2, 1)))
	}

	// A run of changed rows shows all its removed lines, then all its added
	// lines, the way a unified diff reads.
	var added []string
	flush := func() {
		out = append(out, added...)
		added = nil
	}
	for _, r := range rows {
		switch {
		case r.sep != "":
			flush()
			out = append(out, hunkStyle.Render(truncateCells(r.sep, w)))
		case r.oldKind == ' ':
			flush()
			out = append(out, line(r.oldNo, r.newNo, " "+r.oldText, contextCell))
		default:
			if r.oldKind == '-' {
				out = append(out, line(r.oldNo, 0, "-"+r.oldText, removedCell))
			}
			if r.newKind == '+' {
				added = append(added, line(0, r.newNo, "+"+r.newText, addedCell))
			}
		}
	}
	flush()

	return strings.Join(out, "\n")
}

func diffCell(no int, text string, kind byte, colW, numW int) string {
	style := emptyCell
	switch kind {
	case ' ':
		style = contextCell
	case '-':
		style = removedCell
	case '+':
		style = addedCell
	}

	body := strings.Repeat(" ", numW) + " │ "
	if kind != 0 {
		body = fmt.Sprintf("%*d │ ", numW, no) + strings.ReplaceAll(text, "\t", "  ")
	}

	return style.Width(colW).Render(truncateCells(body, max(colW-2, 1)))
}

func numOrBlank(n int) string {
	if n == 0 {
		return ""
	}

	return strconv.Itoa(n)
}

func renderReviewRows(rows []ReviewRow, width int) string {
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		badge := badgeText[r.Kind]
		if badge == "" {
			badge = r.Kind
		}
		style, ok := badgeStyles[r.Kind]
		if !ok {
			style = hintStyle
		}

		line := "  " + style.Render(fmt.Sprintf("%-*s", badgeWidth, badge)) + " " + agentStyle.Render(r.Text)
		if r.Risk != "" {
			line += "  " + riskStyle.Render("!! "+r.Risk)
		}
		if width > 0 && lipgloss.Width(line) > width {
			plain := "  " + fmt.Sprintf("%-*s", badgeWidth, badge) + " " + r.Text
			if r.Risk != "" {
				plain += "  !! " + r.Risk
			}
			line = style.Render(truncateCells(plain, width))
		}
		out = append(out, line)
	}

	return strings.Join(out, "\n")
}

// plain is the block as text, for a terminal without the interface.
func (b ReviewBlock) plain() string {
	var s strings.Builder
	if b.Title != "" {
		s.WriteString(b.Title)
		if b.Meta != "" {
			s.WriteString("  " + b.Meta)
		}
		s.WriteString("\n")
	}
	if b.Risk != "" {
		s.WriteString("!! " + b.Risk + "\n")
	}
	for _, n := range b.Notes {
		s.WriteString(n + "\n")
	}
	for _, l := range b.Diff {
		s.WriteString(l + "\n")
	}
	for _, r := range b.Rows {
		fmt.Fprintf(&s, "  %-*s %s", badgeWidth, r.Kind, r.Text)
		if r.Risk != "" {
			s.WriteString("  !! " + r.Risk)
		}
		s.WriteString("\n")
	}

	return s.String()
}
