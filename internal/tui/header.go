package tui

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/charmbracelet/lipgloss"
)

// titleSpaced is the header title, letter-spaced so it reads a size larger
// in a terminal, where the font size is fixed. It is plain ASCII on purpose:
// fullwidth letters (Ｏｐｔｉｎｅ) are counted as two cells but some
// terminals draw them wider, which pushed the directory off the screen.
// titleSmall is the same word unspaced, for screens too narrow for it.
const (
	titleSpaced = "O p t i n e"
	titleSmall  = "Optine."
)

const (
	headerMargin = 2 // cells kept free at each screen edge
	headerGap    = 4 // minimum cells between neighbouring fields

	// minHeaderSide is the narrowest room worth showing a cut side in.
	minHeaderSide = 4
)

// userHome is replaced by ~ in the directory; a variable so tests can pin it.
var userHome, _ = os.UserHomeDir()

// modelWithEffort is the header's model text: the model, then the /effort
// level when one is set, e.g. "qwen3:8b · effort high".
func modelWithEffort(model, effort string) string {
	if model == "" || effort == "" || effort == "default" {
		return model
	}

	return model + " · effort " + effort
}

// secureLabel is the header's Secure Mode indicator, "" in Casual Mode.
func secureLabel(staged int) string {
	switch {
	case staged < 0:
		return ""
	case staged == 0:
		return " · secure · nothing staged"
	}

	return " · secure · " + strconv.Itoa(staged) + " staged"
}

// headerSides lists the center text (provider, model, session) and the
// right text (directory) from longest to shortest form.
func headerSides(providerName, modelName, sessionUID, workdir string) (center, right []string) {
	meta := func(sess string) string {
		parts := make([]string, 0, 3)
		for _, p := range []string{providerName, modelName, sess} {
			if p != "" {
				parts = append(parts, p)
			}
		}
		return strings.Join(parts, " · ")
	}

	if sessionUID != "" {
		center = append(center, meta("sess "+sessionUID), meta("sess "+shortSessionUID(sessionUID)))
	}
	center = append(center, meta(""))
	if modelName != "" && providerName != "" {
		center = append(center, modelName)
	}

	if workdir != "" {
		right = []string{"Directory: " + workdir, tildePath(workdir), filepath.Base(workdir)}
	}

	return center, right
}

// headerBar renders the header row at width: the title at the top left,
// provider, model and session exactly centered, the directory at the top
// right. The center and the directory take their longest forms that fit;
// the large title stays until even the shortest forms do not fit, then the
// small one is used, and past that the center and directory are cut.
// width <= 0 means unknown.
func headerBar(width int, providerName, modelName, sessionUID, workdir string) string {
	center, right := headerSides(providerName, modelName, sessionUID, workdir)

	if width <= 0 {
		return strings.TrimSpace(titleStyle.Render(titleSpaced) + "  " + headerInfoStyle.Render(first(center)) + "  " + headerInfoStyle.Render(first(right)))
	}

	centers := center
	if len(centers) == 0 {
		centers = []string{""} // still lay a header with no center text out once
	}
	for _, title := range []string{titleSpaced, titleSmall} {
		for _, c := range centers {
			leftRoom, rightRoom := headerRooms(width, c)
			if lipgloss.Width(title) > leftRoom {
				continue
			}
			if r, ok := longestFitting(right, rightRoom); ok {
				return layoutHeader(width, title, c, r)
			}
		}
	}

	// Nothing fits whole: small title at the left, the center cut so it keeps
	// the same clearance on both sides, and the directory cut to what is left.
	titleWidth := lipgloss.Width(titleSmall)
	if titleWidth+headerMargin > width {
		return titleStyle.Render(cutCells(titleSmall, width))
	}

	c := fitHeaderSide(last(center), width-2*(headerMargin+titleWidth+headerGap), false)
	_, rightRoom := headerRooms(width, c)
	if c == "" {
		rightRoom = width - headerMargin - titleWidth - headerGap - headerMargin
	}

	r, ok := longestFitting(right, rightRoom)
	if !ok {
		r = fitHeaderSide(last(right), rightRoom, true)
	}

	return layoutHeader(width, titleSmall, c, r)
}

// headerRooms is the space left and right of a centered text.
func headerRooms(width int, center string) (leftRoom, rightRoom int) {
	centerWidth := lipgloss.Width(center)
	start := (width - centerWidth) / 2

	return start - headerMargin - headerGap, width - start - centerWidth - headerGap - headerMargin
}

// longestFitting returns the first form that fits room. An empty list fits
// anywhere, as nothing.
func longestFitting(forms []string, room int) (string, bool) {
	if len(forms) == 0 {
		return "", true
	}

	for _, f := range forms {
		if lipgloss.Width(f) <= room {
			return f, true
		}
	}

	return "", false
}

// layoutHeader places the title at the left edge, the center text centered
// on the screen and the directory at the right edge.
func layoutHeader(width int, title, center, right string) string {
	var b strings.Builder

	b.WriteString(strings.Repeat(" ", headerMargin) + titleStyle.Render(title))
	used := headerMargin + lipgloss.Width(title)

	if center != "" {
		centerWidth := lipgloss.Width(center)
		start := (width - centerWidth) / 2
		b.WriteString(strings.Repeat(" ", max(0, start-used)) + headerInfoStyle.Render(center))
		used = max(used, start) + centerWidth
	}

	if right != "" {
		pad := width - headerMargin - lipgloss.Width(right) - used
		b.WriteString(strings.Repeat(" ", max(0, pad)) + headerInfoStyle.Render(right))
	}

	return b.String()
}

func first(forms []string) string {
	if len(forms) == 0 {
		return ""
	}

	return forms[0]
}

func last(forms []string) string {
	if len(forms) == 0 {
		return ""
	}

	return forms[len(forms)-1]
}

// fitHeaderSide cuts text to room cells behind an ellipsis: its end, or its
// start when keepEnd is set (the directory, whose end names the project).
// Room narrower than minHeaderSide shows nothing.
func fitHeaderSide(text string, room int, keepEnd bool) string {
	if lipgloss.Width(text) <= room {
		return text
	}
	if room < minHeaderSide {
		return ""
	}

	runes := []rune(text)
	for len(runes) > 0 && lipgloss.Width(string(runes))+1 > room {
		if keepEnd {
			runes = runes[1:]
		} else {
			runes = runes[:len(runes)-1]
		}
	}

	if keepEnd {
		return "…" + string(runes)
	}

	return string(runes) + "…"
}

// shortSessionUID keeps the random suffix of a session UID, which is what
// tells sessions started on the same day apart.
func shortSessionUID(uid string) string {
	if i := strings.LastIndex(uid, "-"); i >= 0 && i < len(uid)-1 {
		return uid[i+1:]
	}

	return uid
}

// tildePath writes a path under the home directory as ~/...
func tildePath(p string) string {
	switch {
	case userHome == "":
		return p
	case p == userHome:
		return "~"
	}

	if rest, ok := strings.CutPrefix(p, userHome+string(filepath.Separator)); ok {
		return "~" + string(filepath.Separator) + rest
	}

	return p
}
