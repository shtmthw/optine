package tui

import "github.com/charmbracelet/lipgloss"

// Every color and style the interface uses. Where two parts of the screen
// look the same they share one style, so they cannot drift apart.

// Fills, and the text drawn on them, look the same on every terminal.
const (
	colorAccent   = lipgloss.Color("99") // the purple accent
	colorWhite    = lipgloss.Color("231")
	colorSilver   = lipgloss.Color("#D3D3D3")
	colorYellow   = lipgloss.Color("11")
	colorLavender = lipgloss.Color("141") // hovered buttons, command names
	colorGreen    = lipgloss.Color("42")
	colorRed      = lipgloss.Color("203")
	colorGreyFill = lipgloss.Color("237") // bash blocks, command boxes, code spans
	colorCodeFill = lipgloss.Color("235") // fenced code
	colorOldFill  = lipgloss.Color("52")  // removed lines
	colorNewFill  = lipgloss.Color("22")  // added lines
	colorWebFill  = lipgloss.Color("58")
)

// Text drawn straight on the terminal's own background has a darker variant
// for light terminals, where the light one could not be read.
var (
	textBright   = lipgloss.AdaptiveColor{Light: "16", Dark: "231"}
	textAgent    = lipgloss.AdaptiveColor{Light: "236", Dark: "253"}
	textSilver   = lipgloss.AdaptiveColor{Light: "240", Dark: "#D3D3D3"}
	textMuted    = lipgloss.AdaptiveColor{Light: "242", Dark: "245"}
	textHint     = lipgloss.AdaptiveColor{Light: "243", Dark: "244"}
	textYellow   = lipgloss.AdaptiveColor{Light: "130", Dark: "11"}
	textLavender = lipgloss.AdaptiveColor{Light: "55", Dark: "141"}
	textGreen    = lipgloss.AdaptiveColor{Light: "28", Dark: "42"}
	textRed      = lipgloss.AdaptiveColor{Light: "160", Dark: "203"}
)

// Header, chat and status rows.
var (
	// The header title takes the accent; the provider/model/session and the
	// directory beside it take the light grey.
	titleStyle      = lipgloss.NewStyle().Bold(true).Italic(true).Foreground(colorAccent)
	headerInfoStyle = lipgloss.NewStyle().Italic(true).Foreground(textSilver)

	// The user stays bright white so it out-contrasts the colored agent
	// text. Launcher titles share it.
	userStyle    = lipgloss.NewStyle().Bold(true).Foreground(textBright)
	agentStyle   = lipgloss.NewStyle().Foreground(textAgent)
	headingStyle = lipgloss.NewStyle().Bold(true).Foreground(textAgent)
	errorStyle   = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("196"))
	// eventStyle is for events, plain tool output and the harness's closing
	// lines under file views.
	eventStyle = lipgloss.NewStyle().Italic(true).Faint(true)
	hintStyle  = lipgloss.NewStyle().Foreground(textHint)

	// accentStyle is the purple of the <current> marker, quote rails and
	// table rules; accentItalicStyle the "thinking..." row and file metadata.
	accentStyle       = lipgloss.NewStyle().Foreground(colorAccent)
	accentItalicStyle = lipgloss.NewStyle().Italic(true).Foreground(colorAccent)
	// noticeStyle is the yellow of the loading, compacting and interrupt
	// rows and of launcher notices.
	noticeStyle = lipgloss.NewStyle().Italic(true).Foreground(textYellow)

	// approvalStyle is the question a run waits on; it should catch the eye.
	approvalStyle = lipgloss.NewStyle().Bold(true).Foreground(textYellow)
	promptStyle   = lipgloss.NewStyle().Bold(true).Foreground(colorAccent)
	// selectionStyle is text selected with the mouse, cursorStyle the
	// character the prompt's cursor is on.
	selectionStyle = lipgloss.NewStyle().Reverse(true)
	cursorStyle    = lipgloss.NewStyle().Reverse(true)
	// reviewRuleStyle is the white rule across the screen that sets the
	// review's list apart from the conversation.
	reviewRuleStyle = lipgloss.NewStyle().Foreground(lipgloss.AdaptiveColor{Light: "240", Dark: "255"})
	// selectedStyle is a purple button: approval choices and the picker's
	// selected row.
	selectedStyle    = lipgloss.NewStyle().Bold(true).Foreground(colorWhite).Background(colorAccent).Padding(0, 1)
	optionHoverStyle = selectedStyle.Background(colorLavender)
)

// Markdown.
var (
	quoteTextBase       = lipgloss.NewStyle().Italic(true).Faint(true).Foreground(colorAccent)
	codeBlockStyle      = lipgloss.NewStyle().Foreground(colorSilver).Background(colorCodeFill).Padding(0, 1)
	codeBlockTitleStyle = lipgloss.NewStyle().Bold(true).Foreground(colorAccent).Background(colorCodeFill).Padding(0, 1)
)

// Titled panels: file views, tool blocks and command boxes.
var (
	panelBodyBase  = lipgloss.NewStyle().Foreground(colorWhite).Padding(0, 1)
	panelTitleBase = lipgloss.NewStyle().Bold(true).Foreground(colorWhite).Padding(0, 1)

	fileNameStyle = lipgloss.NewStyle().Bold(true).Foreground(textSilver)

	oldPanelStyle = panelBodyBase.Background(colorOldFill)
	newPanelStyle = panelBodyBase.Background(colorNewFill)
	oldTitleStyle = panelTitleBase.Background(colorOldFill)
	newTitleStyle = panelTitleBase.Background(colorNewFill)

	// The rail between the side-by-side old and new panels.
	columnDividerStyle = lipgloss.NewStyle().Border(lipgloss.NormalBorder(), false, true, false, false).BorderForeground(colorAccent)

	// Grey panels: bash blocks and slash command output.
	greyTitleStyle = panelTitleBase.Background(colorGreyFill)
	greyBodyStyle  = panelBodyBase.Background(colorGreyFill)

	webTitleStyle = panelTitleBase.Foreground(colorYellow).Background(colorWebFill)
	webBodyStyle  = panelBodyBase.Background(colorWebFill)

	toolNameStyle = lipgloss.NewStyle().Bold(true).Foreground(textMuted)

	// The exit code closing a bash block, on the block's fill.
	exitOKStyle   = lipgloss.NewStyle().Foreground(colorGreen).Background(colorGreyFill)
	exitFailStyle = lipgloss.NewStyle().Bold(true).Foreground(colorRed).Background(colorGreyFill)

	// The /help list: command names stand out from what they do.
	helpNameStyle = lipgloss.NewStyle().Bold(true).Foreground(colorLavender).Background(colorGreyFill)
	helpDescStyle = lipgloss.NewStyle().Foreground(colorWhite).Background(colorGreyFill)
)

// Picker and command palette.
var (
	pickerRowStyle    = lipgloss.NewStyle().Padding(0, 1)
	pickerSearchStyle = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(lipgloss.AdaptiveColor{Light: "240", Dark: "255"}).Padding(0, 1)
	pickerBoxStyle    = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(colorAccent).Padding(1, 2, 0, 2)

	paletteNameStyle     = lipgloss.NewStyle().Bold(true).Foreground(textLavender)
	paletteDescStyle     = lipgloss.NewStyle().Foreground(lipgloss.AdaptiveColor{Light: "238", Dark: "250"})
	paletteSelectedStyle = lipgloss.NewStyle().Bold(true).Foreground(colorWhite).Background(colorAccent)
)

// Launcher.
var (
	launcherDoneStyle  = lipgloss.NewStyle().Foreground(textMuted)
	launcherCheckStyle = lipgloss.NewStyle().Bold(true).Foreground(textGreen)

	taglineStyle = lipgloss.NewStyle().Italic(true).Foreground(textMuted)
	wordmark     = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#7D56F4"))
)
