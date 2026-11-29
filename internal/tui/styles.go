package tui

import "github.com/charmbracelet/lipgloss"

// Every color and style the interface uses. Where two parts of the screen
// look the same they share one style, so they cannot drift apart.

const (
	colorAccent   = lipgloss.Color("99")  // the purple accent
	colorLavender = lipgloss.Color("141") // hovered buttons, command names
	colorWhite    = lipgloss.Color("231")
	colorAgent    = lipgloss.Color("253") // agent text
	colorSilver   = lipgloss.Color("#D3D3D3")
	colorYellow   = lipgloss.Color("11")
	colorMuted    = lipgloss.Color("245")
	colorHint     = lipgloss.Color("241")
	colorGreyFill = lipgloss.Color("237") // bash blocks, command boxes, code spans
	colorCodeFill = lipgloss.Color("235") // fenced code
	colorOldFill  = lipgloss.Color("52")  // removed lines
	colorNewFill  = lipgloss.Color("22")  // added lines
	colorWebFill  = lipgloss.Color("58")
)

// Header, chat and status rows.
var (
	// The header title takes the accent; the provider/model/session and the
	// directory beside it take the light grey.
	titleStyle      = lipgloss.NewStyle().Bold(true).Italic(true).Foreground(colorAccent)
	headerInfoStyle = lipgloss.NewStyle().Italic(true).Foreground(colorSilver)

	// The user stays bright white so it out-contrasts the colored agent
	// text. Launcher titles share it.
	userStyle    = lipgloss.NewStyle().Bold(true).Foreground(colorWhite)
	agentStyle   = lipgloss.NewStyle().Foreground(colorAgent)
	headingStyle = lipgloss.NewStyle().Bold(true).Foreground(colorAgent)
	errorStyle   = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("196"))
	// eventStyle is for events, plain tool output and the harness's closing
	// lines under file views.
	eventStyle = lipgloss.NewStyle().Italic(true).Faint(true)
	hintStyle  = lipgloss.NewStyle().Foreground(colorHint)

	// accentStyle is the purple of the <current> marker, quote rails and
	// table rules; accentItalicStyle the "thinking..." row and file metadata.
	accentStyle       = lipgloss.NewStyle().Foreground(colorAccent)
	accentItalicStyle = lipgloss.NewStyle().Italic(true).Foreground(colorAccent)
	// noticeStyle is the yellow of the loading, compacting and interrupt
	// rows and of launcher notices.
	noticeStyle = lipgloss.NewStyle().Italic(true).Foreground(colorYellow)

	approvalStyle = lipgloss.NewStyle().Bold(true)
	// selectionStyle is text selected with the mouse.
	selectionStyle = lipgloss.NewStyle().Reverse(true)
	// reviewRuleStyle is the white rule across the screen that sets the
	// review's list apart from the conversation.
	reviewRuleStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("255"))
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

	fileNameStyle = lipgloss.NewStyle().Bold(true).Foreground(colorSilver)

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

	toolNameStyle = lipgloss.NewStyle().Bold(true).Foreground(colorMuted)
)

// Picker and command palette.
var (
	pickerRowStyle    = lipgloss.NewStyle().Padding(0, 1)
	pickerSearchStyle = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(lipgloss.Color("255")).Padding(0, 1)
	pickerBoxStyle    = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(colorAccent).Padding(1, 2, 0, 2)

	paletteNameStyle     = lipgloss.NewStyle().Bold(true).Foreground(colorLavender)
	paletteDescStyle     = lipgloss.NewStyle().Foreground(lipgloss.Color("250"))
	paletteSelectedStyle = lipgloss.NewStyle().Bold(true).Foreground(colorWhite).Background(colorAccent)
)

// Launcher.
var (
	launcherPromptStyle = lipgloss.NewStyle().Bold(true).Foreground(colorAccent)
	launcherDoneStyle   = lipgloss.NewStyle().Foreground(colorMuted)
	launcherCheckStyle  = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("42"))

	taglineStyle = lipgloss.NewStyle().Italic(true).Foreground(colorMuted)
	wordmark     = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#7D56F4"))
)
