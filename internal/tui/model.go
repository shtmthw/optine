package tui

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/atotto/clipboard"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/shtmthw/optine/internal/approval"
	"github.com/shtmthw/optine/internal/harnessSession"
	"github.com/shtmthw/optine/internal/slashCommands"
)

// AgentFunc is the interface between the TUI and the agent.
// The TUI does not care how the agent works internally.
// reader is the approval/input source the harness should block on; the TUI
// feeds it from the approval channel when the user answers a prompt.
type AgentFunc func(
	ctx context.Context,
	provider string,
	modelName string,
	userMessage string,
	reader *bufio.Reader,
) (AgentResult, error)

// AgentResult is one agent turn. Non-nil Messages replaces the visible
// conversation; /resume and /restore use it to swap sessions atomically.
// Input, when set, goes into the input line if the user has not typed there
// meanwhile; /rewind uses it to hand back the message it rewound past.
type AgentResult struct {
	Response string
	Messages []Message
	Input    string
}

// Roles a Message can have.
const (
	roleUser       = "user"
	roleAgent      = "agent"
	roleError      = "error"
	roleEvent      = "event"
	roleToolResult = "tool"
	roleToolCall   = "tool_call"
	// roleHelp is the /help command list. It is display-only: the agent
	// never sees it and it is not part of the saved transcript.
	roleHelp = "help"
	// roleReview is one block of a Secure Mode review (Message.Review).
	roleReview = "review"
	// roleCommand is the output of a slash command, shown in a grey box. Its
	// first line is the command, the rest is what the command printed.
	roleCommand = "command"
)

type Message struct {
	Role    string
	Content string
	Review  *ReviewBlock // roleReview only
	// Expanded shows all of a review list's rows, not just the first
	// reviewRowsShown; clicking its "show more" row toggles it.
	Expanded bool
}

// approvalOption is one clickable "[y] once" style hotspot.
type approvalOption struct {
	row        int // counted from the first row of buttons
	start, end int // column range [start, end) on that row
	answer     string
}

// approvalChoices are the buttons shown while an approval is pending, unless
// the prompt brings its own (approvalRequestedMsg.choices).
var approvalChoices = []approval.Choice{
	{Key: "y", Label: "[y] once"},
	{Key: "a", Label: "[a] always"},
	{Key: "n", Label: "[N] no"},
}

const (
	// escWindow is how long the first Esc stays armed; a second Esc inside
	// it interrupts the running agent loop.
	escWindow = 3 * time.Second

	escHint          = "press esc again to interrupt"
	interruptingText = "interrupting... saving session"
	compactingText   = "compacting..."

	// promptPlaceholder fills the empty prompt with the key hints.
	promptPlaceholder = "/ for commands · esc twice to interrupt · alt+c copy reply · pgup/pgdn scroll"

	wheelStep   = 3     // lines scrolled per mouse-wheel notch
	buttonGap   = "   " // spacing between approval buttons
	windowPad   = "  "  // left margin inside the approval window
	cursorGlyph = "█"
)

type Model struct {
	ctx       context.Context
	provider  string
	modelName string
	workdir   string
	agent     AgentFunc
	reader    *bufio.Reader

	sessionUID string

	// effort is the session's /effort level, shown beside the model unless
	// it is the default.
	effort string
	// secureStaged is Secure Mode's staged-entry count for the header; -1
	// in Casual Mode.
	secureStaged int

	input    string
	cursor   int // rune index into input
	messages []Message
	busy     bool

	// runCancel cancels the context of the agent run in flight; nil when
	// idle. Each run gets its own context so an interrupt never touches the
	// program-wide one.
	runCancel context.CancelFunc

	// Double-Esc interrupt. The first Esc arms it and shows escHint; a
	// second Esc within escWindow cancels the run. escSeq tells a stale
	// expiry tick apart from the current arming.
	escArmed     bool
	escSeq       int
	interrupting bool // cancel sent, waiting for the harness to wind down and commit

	// modelLoading shows a yellow loader row while /model loads a model into
	// memory (Ollama) to read its context length.
	modelLoading bool
	loadingModel string

	// compacting swaps the busy spinner's text for "compacting..." while the
	// session is being compacted (/compact, auto, or in the middle of a run).
	compacting bool

	approvalCh      chan<- string
	pendingApproval bool
	approvalButtons []approval.Choice // buttons of the pending prompt; nil means approvalChoices

	// A drag over the conversation selects text, copied when the button is
	// let go. Points are {history line, screen column}; lines index the
	// whole history, so a selection stays on its text while it scrolls.
	selAnchor, selHead [2]int
	selecting          bool   // the left button is down after a press in the history
	selShown           bool   // a selection is highlighted
	copyNote           string // "copied 42 characters" in the prompt row, "" for none
	copySeq            int    // matches copyExpiredMsg to the latest note
	approvalTitle      string // question of the pending prompt; "" means the default title
	hovered            string // answer of the approval button under the cursor, "" if none

	// clicks is a pointer so View (value receiver) can record hotspots
	// that the next Update can read.
	clicks *clickTargets

	// cache is a pointer for the same reason: View writes the rendered
	// static history back into the model it was called on.
	cache *renderCache

	spinnerFrame int
	height       int
	width        int
	scroll       int // lines scrolled up from the bottom of the history

	picker pickerState

	// palette suggests slash commands while the input starts with "/".
	palette commandPalette

	// quitRequested is set by /quit so Run can tell the caller to exit
	// optine instead of returning to the launcher.
	quitRequested bool

	// commandRun is the slash command in flight, "" during a normal agent
	// run. Lines it prints are gathered into one roleCommand box, at
	// commandMsg in messages (-1 until the first line arrives).
	commandRun string
	commandMsg int
}

// clickTargets is written by View and read by Update.
type clickTargets struct {
	row       int // screen row the approval buttons start on
	opts      []approvalOption
	visible   bool // whether the buttons are on screen right now
	maxScroll int  // largest valid Model.scroll for the current content

	historyStart int // index in the history lines of the top screen row
	historyRows  int // screen rows the history takes

	pickerVisible  bool // whether the picker list is on screen
	pickerFirstRow int  // screen row of the first picker row
	pickerCount    int  // number of visible picker rows
	pickerOffset   int  // index of the first visible picker row
	pickerTotal    int  // number of rows in the current filter
	pickerBoxLeft  int  // screen column of the picker box's left edge
	pickerBoxWidth int  // rendered width of the picker box

	paletteVisible  bool // whether command suggestions are on screen
	paletteFirstRow int  // screen row of the first suggestion
	paletteStart    int  // index of the first visible suggestion
	paletteRows     int  // number of visible suggestions
}

// Messages the running program receives.
type (
	// escExpiredMsg disarms the first Esc once escWindow has passed.
	escExpiredMsg struct{ seq int }

	// copyExpiredMsg takes the "copied" note away after copyNoteTime.
	copyExpiredMsg struct{ seq int }

	agentFinishedMsg struct {
		response string
		swap     []Message
		input    string
		err      error
	}

	// logLineMsg carries text that used to be written to stdout via
	// log.Println.
	logLineMsg struct{ text string }

	// transcriptEventMsg carries one live assistant or tool message.
	transcriptEventMsg struct{ role, content string }

	// approvalRequestedMsg is sent when the harness asks for approval, routed
	// from harnessPermissions.AskFunc through internal/approval.
	// choices are the prompt's own buttons (nil means approvalChoices) and
	// question its own title ("" means the default one).
	approvalRequestedMsg struct {
		question string
		choices  []approval.Choice
	}

	// sessionChangedMsg carries the UID of the active session, set on the
	// first run and whenever /resume swaps sessions.
	sessionChangedMsg struct{ uid string }

	// modelChangedMsg carries the provider and model selected via /model so
	// the status line can be updated mid-session.
	modelChangedMsg struct{ provider, model, UID string }

	// effortChangedMsg carries the level /effort picked to the header.
	effortChangedMsg struct{ level string }

	// secureChangedMsg carries Secure Mode's staged count (-1: Casual Mode).
	secureChangedMsg struct{ staged int }

	// commandsChangedMsg replaces the session's slash commands, when /sandb
	// turns Secure Mode on or a session in the other mode is opened.
	commandsChangedMsg struct{ commands []slashCommands.Command }

	// modelLoadingMsg toggles the yellow loader row shown while a model is
	// being loaded into memory to read its context length.
	modelLoadingMsg struct {
		active bool
		model  string
	}

	// compactingMsg toggles the "compacting..." spinner text.
	compactingMsg struct{ active bool }

	tickMsg struct{}
)

// send delivers msg to the running interface, if there is one.
func send(msg tea.Msg) {
	if activeProgram != nil {
		activeProgram.Send(msg)
	}
}

// NotifyModelChanged pushes a provider/model update into the active TUI so its
// status line stays in sync with a /model selection.
func NotifyModelChanged(provider, model, UID string) {
	send(modelChangedMsg{provider: provider, model: model, UID: UID})
}

// NotifyEffortChanged updates the effort shown in the active TUI's header.
// "" or "default" shows none.
func NotifyEffortChanged(level string) {
	send(effortChangedMsg{level: level})
}

// SetSecure shows Secure Mode in the header with staged entries waiting for
// review; a negative count means Casual Mode. It also applies to the next
// TUI started.
func SetSecure(staged int) {
	secureMu.Lock()
	secureStatus = staged
	secureMu.Unlock()

	send(secureChangedMsg{staged: staged})
}

func currentSecure() int {
	secureMu.Lock()
	defer secureMu.Unlock()
	return secureStatus
}

var (
	secureMu     sync.Mutex
	secureStatus = -1
)

// NotifyCommands replaces the slash commands the palette and /help offer.
func NotifyCommands(commands []slashCommands.Command) {
	send(commandsChangedMsg{commands: commands})
}

// NotifyModelLoading toggles the yellow "loading <model>..." loader in the
// active TUI. It is used by /model while Ollama loads the selected model.
func NotifyModelLoading(active bool, model string) {
	send(modelLoadingMsg{active: active, model: model})
}

// NotifyCompacting tells the active TUI that a session compaction started or
// ended, so the spinner says "compacting..." instead of "thinking..." meanwhile.
func NotifyCompacting(active bool) {
	send(compactingMsg{active: active})
}

var spinnerFrames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

func New(
	ctx context.Context,
	provider string,
	modelName string,
	workdir string,
	resume []Message,
	agent AgentFunc,
	reader *bufio.Reader,
	approvalCh chan<- string,
) Model {
	m := Model{
		ctx:        ctx,
		provider:   provider,
		modelName:  modelName,
		workdir:    workdir,
		agent:      agent,
		reader:     reader,
		approvalCh: approvalCh,
		clicks:     &clickTargets{},
		cache:      &renderCache{dirty: true},

		secureStaged: -1,
	}

	if resume != nil {
		m.messages = append([]Message(nil), resume...)
	}

	return m
}

func (m Model) Init() tea.Cmd {
	return nil
}

func tick() tea.Cmd {
	return tea.Tick(100*time.Millisecond, func(time.Time) tea.Msg {
		return tickMsg{}
	})
}

// sendApproval hands the user's answer to the harness from a command, so
// Update never blocks on the channel (and can't freeze the UI if the harness
// isn't reading at that moment).
func sendApproval(ch chan<- string, answer string) tea.Cmd {
	return func() tea.Msg {
		ch <- answer
		return nil
	}
}

// optionAt returns the answer of the approval button at cell (x, y), or "" if none.
func optionAt(c *clickTargets, x, y int) string {
	if !c.visible {
		return ""
	}

	for _, opt := range c.opts {
		if y == c.row+opt.row && x >= opt.start && x < opt.end {
			return opt.answer
		}
	}

	return ""
}

// ---------------------------------------------------------------------------
// Update
// ---------------------------------------------------------------------------

func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if m.scroll <= 0 || m.picker.active() {
		return m.handle(msg)
	}

	// The scroll offset counts from the bottom, so lines added while the
	// user reads further up would push that text away. Grow the offset with
	// them, unless the message itself scrolled or changed the layout.
	before := m.historyHeight()
	updated, cmd := m.handle(msg)
	next, ok := updated.(Model)
	if ok && next.scroll == m.scroll && next.width == m.width && next.height == m.height {
		next.scroll = max(next.scroll+next.historyHeight()-before, 0)
		return next, cmd
	}

	return updated, cmd
}

// historyHeight is the number of lines in the whole conversation.
func (m Model) historyHeight() int {
	static, live, _, _ := m.historyLines()
	return len(static) + len(live)
}

func (m Model) handle(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {

	case tea.KeyMsg:
		return m.updateKey(msg)

	case tea.MouseMsg:
		return m.updateMouse(msg)

	case tea.WindowSizeMsg:
		m.height = msg.Height
		m.width = msg.Width
		if m.picker.active() {
			m.ensurePickerCursorVisible()
		}

	case agentFinishedMsg:
		m.finishRun(msg)

	case logLineMsg:
		switch {
		case m.commandRun != "" && m.commandMsg >= 0 && m.commandMsg < len(m.messages):
			m.messages[m.commandMsg].Content += "\n" + msg.text
		case m.commandRun != "":
			m.commandMsg = len(m.messages)
			m.messages = append(m.messages, Message{Role: roleCommand, Content: m.commandRun + "\n" + msg.text})
		default:
			m.messages = append(m.messages, Message{Role: roleEvent, Content: msg.text})
		}
		m.cache.invalidate()

	case transcriptEventMsg:
		m.messages = append(m.messages, Message{Role: msg.role, Content: msg.content})
		m.cache.invalidate()

	case approvalRequestedMsg:
		if m.interrupting {
			// The harness reached a prompt before it saw the cancel; deny
			// it so the tool never runs and the loop can wind down.
			return m, sendApproval(m.approvalCh, "n")
		}
		m.pendingApproval = true
		m.approvalButtons, m.approvalTitle = msg.choices, msg.question
		m.hovered = ""
		m.scroll = 0 // make sure the prompt is on screen

	case sessionChangedMsg:
		m.sessionUID = msg.uid
		m.cache.invalidate()

	case modelChangedMsg:
		m.provider = msg.provider
		m.modelName = msg.model
		if msg.UID != "" {
			m.sessionUID = msg.UID
		}
		m.cache.invalidate()

	case effortChangedMsg:
		m.effort = msg.level
		m.cache.invalidate()

	case secureChangedMsg:
		m.secureStaged = msg.staged
		m.cache.invalidate()

	case reviewMsg:
		block := msg.block
		replaced := false
		if msg.replace && block.Key != "" {
			for i := range m.messages {
				if r := m.messages[i].Review; r != nil && r.Key == block.Key {
					m.messages[i].Review = &block
					replaced = true
					break
				}
			}
		}
		if !replaced {
			m.messages = append(m.messages, Message{Role: roleReview, Review: &block})
			// Lines printed after the block start a new box below it, so
			// the conversation keeps the order things happened in.
			m.commandMsg = -1
		}
		m.scroll = 0
		m.cache.invalidate()

	case removeReviewMsg:
		kept := make([]Message, 0, len(m.messages))
		for _, message := range m.messages {
			if r := message.Review; r == nil || r.Key != msg.key {
				kept = append(kept, message)
			}
		}
		m.messages = kept
		m.commandMsg = -1 // indexes moved; the next line starts a new box
		m.cache.invalidate()

	case commandsChangedMsg:
		m.palette.commands = msg.commands
		m.cache.invalidate()

	case modelLoadingMsg:
		m.modelLoading = msg.active
		if msg.model != "" {
			m.loadingModel = msg.model
		}

	case compactingMsg:
		m.compacting = msg.active

	case pickerOpenMsg:
		m.openPicker(msg)

	case escExpiredMsg:
		if msg.seq == m.escSeq {
			m.escArmed = false
		}

	case copyExpiredMsg:
		if msg.seq == m.copySeq {
			m.copyNote = ""
		}

	case tickMsg:
		if m.busy || m.modelLoading {
			m.spinnerFrame = (m.spinnerFrame + 1) % len(spinnerFrames)
			return m, tick()
		}
	}

	return m, nil
}

// finishRun resets the run state and adds what the run ended with: a swapped
// conversation, the interrupt marker, the error, or the reply.
func (m *Model) finishRun(msg agentFinishedMsg) {
	m.commandRun, m.commandMsg = "", -1
	m.busy, m.compacting = false, false
	m.pendingApproval, m.hovered = false, ""
	m.escArmed, m.interrupting = false, false
	if m.runCancel != nil {
		m.runCancel() // release the run's context
		m.runCancel = nil
	}

	switch {
	case msg.swap != nil:
		// /resume and /restore replace the old conversation wholesale.
		m.messages = msg.swap
		m.scroll = 0
	case errors.Is(msg.err, context.Canceled):
		// A user interrupt is not a failure. The harness has already
		// committed the partial run; show the same marker a resumed
		// transcript shows for it.
		m.messages = append(m.messages, Message{Role: roleEvent, Content: harnessSession.InterruptedNotice})
	case msg.err != nil:
		m.messages = append(m.messages, Message{Role: roleError, Content: msg.err.Error()})
	case strings.TrimSpace(msg.response) != "":
		m.messages = append(m.messages, Message{Role: roleAgent, Content: msg.response})
	}

	if msg.input != "" && m.input == "" {
		m.setInput(string(promptSafe([]rune(msg.input))))
	}

	m.cache.invalidate()
}

// setInput replaces the prompt text, puts the cursor at its end and reopens
// the command palette.
func (m *Model) setInput(s string) {
	m.input = s
	m.cursor = runeLen(s)
	m.palette.reset()
}

func (m Model) updateKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	// A key ends a mouse selection and its "copied" note.
	m.selShown, m.selecting, m.copyNote = false, false, ""

	if m.picker.active() {
		return m.updatePickerKey(msg)
	}

	if m.paletteShown() {
		if next, cmd, handled := m.updatePaletteKey(msg); handled {
			return next, cmd
		}
	}

	before := m.input
	next, cmd := m.updateInputKey(msg)

	// Any edit to the input reopens the palette at its first suggestion.
	if nm, ok := next.(Model); ok && nm.input != before {
		nm.palette.reset()
		next = nm
	}

	return next, cmd
}

// paletteShown reports whether command suggestions are on screen: the input
// is a lone slash word, nothing else owns the keyboard, and something matches.
func (m Model) paletteShown() bool {
	if m.busy || m.pendingApproval || m.picker.active() {
		return false
	}

	return len(m.palette.matches(m.input)) > 0
}

// updatePaletteKey handles the keys the palette owns. Anything else falls
// through to normal input editing.
func (m Model) updatePaletteKey(msg tea.KeyMsg) (tea.Model, tea.Cmd, bool) {
	switch msg.String() {
	case "up", "ctrl+p":
		m.palette.move(-1, len(m.palette.matches(m.input)))
		return m, nil, true

	case "down", "ctrl+n":
		m.palette.move(1, len(m.palette.matches(m.input)))
		return m, nil, true

	case "tab":
		if c, ok := m.palette.highlighted(m.input); ok {
			m.setInput(c.Name)
		}
		return m, nil, true

	case "enter":
		if c, ok := m.palette.choice(m.input); ok {
			m.setInput(c.Name)
		}
		next, cmd := m.submit()
		return next, cmd, true

	case "esc":
		m.palette.hidden = true
		return m, nil, true
	}

	return m, nil, false
}

// runPaletteRow runs the suggestion at index i, as if it was typed.
func (m Model) runPaletteRow(i int) (tea.Model, tea.Cmd) {
	matches := m.palette.matches(m.input)
	if i < 0 || i >= len(matches) {
		return m, nil
	}

	m.setInput(matches[i].Name)

	return m.submit()
}

// updateInputKey edits the prompt and handles the global shortcuts.
func (m Model) updateInputKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "ctrl+c":
		return m, tea.Quit

	case "esc":
		return m.pressEsc()

	case "alt+c":
		if text := lastAgentMessage(m.messages); text != "" {
			_ = copyText(text)
		}

	case "enter":
		return m.submit()

	case "pgup":
		m.scroll = m.scrolledBy(m.pageSize())

	case "pgdown":
		m.scroll = m.scrolledBy(-m.pageSize())

	default:
		m.input, m.cursor = editLine(m.input, m.cursor, msg)
	}

	return m, nil
}

// pressEsc implements the double-Esc interrupt: the first press while a run
// is in flight arms it and tells the user a second press will interrupt; the
// second press within escWindow cancels the run.
func (m Model) pressEsc() (tea.Model, tea.Cmd) {
	if !m.busy || m.interrupting || m.runCancel == nil {
		return m, nil
	}

	if !m.escArmed {
		m.escArmed = true
		m.escSeq++
		m.scroll = 0 // make sure the hint is on screen
		seq := m.escSeq

		return m, tea.Tick(escWindow, func(time.Time) tea.Msg {
			return escExpiredMsg{seq: seq}
		})
	}

	return m.interrupt()
}

// interrupt cancels the running agent loop. The harness sees the cancelled
// context, stops at the next safe point (in-flight HTTP request aborted,
// running bash process group killed, remaining tool calls skipped), commits
// the session and returns; agentFinishedMsg then resets the UI.
func (m Model) interrupt() (tea.Model, tea.Cmd) {
	m.escArmed = false
	m.interrupting = true
	m.runCancel()

	if m.pendingApproval {
		// The harness is blocked reading the approval answer and cannot see
		// the cancel until it gets one. Deny: an interrupt must never run a
		// tool.
		return m.answerApproval("n")
	}

	return m, nil
}

// submit handles Enter: it answers a pending approval, or sends the typed
// text to the agent as a new chat message.
func (m Model) submit() (tea.Model, tea.Cmd) {
	if m.picker.active() {
		return m.selectPicker(m.picker.cursor), nil
	}

	// While an approval prompt is pending, whatever the user typed is an
	// answer to that prompt, not a chat message.
	if m.busy && m.pendingApproval {
		return m.answerApproval(strings.TrimSpace(m.input))
	}

	userMessage := strings.TrimSpace(m.input)
	if m.busy || userMessage == "" {
		return m, nil
	}

	// /quit and /help need nothing from the agent, so the interface answers
	// them itself instead of starting a run.
	switch userMessage {
	case "/quit", "/exit", "/q":
		m.quitRequested = true
		return m, tea.Quit

	case "/help", "/h":
		m.messages = append(m.messages, Message{Role: roleHelp, Content: helpContent(m.palette.commands)})
		m.setInput("")
		m.scroll = 0
		m.cache.invalidate()
		return m, nil
	}

	m.commandRun, m.commandMsg = "", -1
	if strings.HasPrefix(userMessage, "/") {
		m.commandRun = strings.Fields(userMessage)[0]
	} else {
		m.messages = append(m.messages, Message{Role: roleUser, Content: userMessage})
		m.cache.invalidate()
	}

	m.input, m.cursor = "", 0
	m.busy = true
	m.spinnerFrame = 0
	m.scroll = 0 // jump to the bottom so the new message is visible

	parent := m.ctx
	if parent == nil {
		parent = context.Background()
	}
	runCtx, cancel := context.WithCancel(parent)
	m.runCancel = cancel
	m.escArmed, m.interrupting = false, false

	return m, tea.Batch(runAgent(runCtx, m.agent, m.provider, m.modelName, userMessage, m.reader), tick())
}

// answerApproval clears the prompt and forwards the answer to the harness.
func (m Model) answerApproval(answer string) (tea.Model, tea.Cmd) {
	m.input, m.cursor = "", 0
	m.pendingApproval, m.hovered = false, ""

	return m, sendApproval(m.approvalCh, answer)
}

func (m Model) updateMouse(msg tea.MouseMsg) (tea.Model, tea.Cmd) {
	if m.picker.active() {
		return m.updatePickerMouse(msg)
	}

	if m.paletteShown() {
		if idx := paletteIndexAt(m.clicks, msg.Y); idx >= 0 {
			switch {
			case msg.Action == tea.MouseActionMotion:
				m.palette.cursor = idx
				return m, nil

			case msg.Action == tea.MouseActionPress && msg.Button == tea.MouseButtonLeft:
				return m.runPaletteRow(idx)
			}
		}
	}

	switch {
	case msg.Button == tea.MouseButtonWheelUp:
		m.scroll = m.scrolledBy(wheelStep)

	case msg.Button == tea.MouseButtonWheelDown:
		m.scroll = m.scrolledBy(-wheelStep)

	case msg.Action == tea.MouseActionMotion && m.selecting && msg.Button == tea.MouseButtonNone:
		// The button was let go outside the window, where the terminal
		// does not report it.
		m.selecting = false
		if m.selShown {
			return m.copySelection()
		}

	case msg.Action == tea.MouseActionMotion && m.selecting:
		m.selHead = m.historyPoint(msg.X, msg.Y)
		m.selShown = m.selHead != m.selAnchor

	case msg.Action == tea.MouseActionMotion:
		m.hovered = ""
		if m.pendingApproval {
			m.hovered = optionAt(m.clicks, msg.X, msg.Y)
		}

	case msg.Action == tea.MouseActionRelease && m.selecting:
		m.selecting = false
		if m.selShown {
			return m.copySelection()
		}

	case msg.Action == tea.MouseActionPress && msg.Button == tea.MouseButtonLeft:
		m.selShown, m.copyNote = false, ""
		if i, ok := m.expanderAt(msg.Y); ok {
			m.messages[i].Expanded = !m.messages[i].Expanded
			m.cache.invalidate()
			return m, nil
		}
		if m.pendingApproval {
			if answer := optionAt(m.clicks, msg.X, msg.Y); answer != "" {
				return m.answerApproval(answer)
			}
		}
		// Anywhere else in the conversation a press starts a selection.
		if msg.Y >= 0 && msg.Y < m.clicks.historyRows {
			m.selAnchor = m.historyPoint(msg.X, msg.Y)
			m.selHead, m.selecting = m.selAnchor, true
		}
	}

	return m, nil
}

// copyText puts text on the clipboard; a variable so tests can catch it.
var copyText = clipboard.WriteAll

// copyNoteTime is how long the "copied" note stays in the prompt row.
const copyNoteTime = 3 * time.Second

// historyPoint is screen cell (x, y) as a {history line, column} point,
// clamped to the history rows on screen.
func (m Model) historyPoint(x, y int) [2]int {
	y = clampInt(y, 0, max(m.clicks.historyRows-1, 0))

	return [2]int{m.clicks.historyStart + y, max(x, 0)}
}

// selectionSpan orders the selection's points.
func (m Model) selectionSpan() (from, to [2]int) {
	from, to = m.selAnchor, m.selHead
	if to[0] < from[0] || (to[0] == from[0] && to[1] < from[1]) {
		from, to = to, from
	}

	return from, to
}

// selectionCols is the column range [a, b) the selection covers on line,
// and whether it covers any of it.
func (m Model) selectionCols(line int) (a, b int, ok bool) {
	if !m.selShown {
		return 0, 0, false
	}
	from, to := m.selectionSpan()
	if line < from[0] || line > to[0] {
		return 0, 0, false
	}

	a, b = 0, 1<<30
	if line == from[0] {
		a = from[1]
	}
	if line == to[0] {
		b = to[1] + 1
	}

	return a, b, true
}

// selectedText is the selected history as plain text: styles stripped and
// the padding panels leave at line ends trimmed.
func (m Model) selectedText() string {
	static, live, _, _ := m.historyLines()
	lines := append(append([]string{}, static...), live...)
	from, to := m.selectionSpan()

	var out []string
	for line := from[0]; line <= to[0] && line < len(lines); line++ {
		a, b, _ := m.selectionCols(line)
		plain := ansi.Strip(lines[line])
		out = append(out, strings.TrimRight(ansi.Cut(plain, a, min(b, ansi.StringWidth(plain))), " "))
	}

	return strings.Join(out, "\n")
}

// copySelection copies the selected text and says so in the prompt row.
func (m Model) copySelection() (tea.Model, tea.Cmd) {
	text := m.selectedText()
	if strings.TrimSpace(text) == "" {
		m.selShown = false
		return m, nil
	}

	m.copyNote = fmt.Sprintf("copied %d characters", utf8.RuneCountInString(text))
	if err := copyText(text); err != nil {
		m.copyNote = "could not copy: no clipboard tool (install wl-clipboard or xclip)"
	}
	m.copySeq++
	seq := m.copySeq

	return m, tea.Tick(copyNoteTime, func(time.Time) tea.Msg { return copyExpiredMsg{seq: seq} })
}

// expanderAt returns the message whose "show more" or "show fewer" row is
// on screen row y.
func (m Model) expanderAt(y int) (int, bool) {
	if m.clicks == nil || m.cache == nil || y < 0 || y >= m.clicks.historyRows {
		return 0, false
	}
	i, ok := m.cache.expanders[m.clicks.historyStart+y]

	return i, ok && i < len(m.messages)
}

// scrolledBy returns the scroll offset after moving delta lines up (positive)
// or down (negative), kept within what the current content allows.
func (m Model) scrolledBy(delta int) int {
	limit := m.clicks.maxScroll
	return clampInt(clampInt(m.scroll, 0, limit)+delta, 0, limit)
}

// pageSize is the number of lines PgUp/PgDn move: half a screen, at least one.
func (m Model) pageSize() int {
	return max(m.height/2, 1)
}

func lastAgentMessage(messages []Message) string {
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Role == roleAgent {
			return messages[i].Content
		}
	}

	return ""
}

func runAgent(ctx context.Context, agent AgentFunc, provider, modelName, userMessage string, reader *bufio.Reader) tea.Cmd {
	return func() tea.Msg {
		result, err := agent(ctx, provider, modelName, userMessage, reader)

		return agentFinishedMsg{
			response: result.Response,
			swap:     result.Messages,
			input:    result.Input,
			err:      err,
		}
	}
}
