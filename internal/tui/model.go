package tui

import (
	"bufio"
	"context"
	"errors"
	"strings"
	"time"

	"github.com/atotto/clipboard"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/mattthew/optine/internal/harnessSession"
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
	// roleCommand is the output of a slash command, shown in a grey box. Its
	// first line is the command, the rest is what the command printed.
	roleCommand = "command"
)

type Message struct {
	Role    string
	Content string
}

// approvalOption is one clickable "[y] once" style hotspot.
type approvalOption struct {
	start, end int // column range [start, end) on the options row
	answer     string
}

// approvalChoices are the buttons shown while an approval is pending.
var approvalChoices = []struct{ label, answer string }{
	{"[y] once", "y"},
	{"[a] always", "a"},
	{"[N] no", "n"},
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

	wheelStep   = 3    // lines scrolled per mouse-wheel notch
	buttonGap   = "  " // spacing between approval buttons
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
	hovered         string // answer of the approval button under the cursor, "" if none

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
	row       int // screen row of the approval buttons
	opts      []approvalOption
	visible   bool // whether the buttons are on screen right now
	maxScroll int  // largest valid Model.scroll for the current content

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
	approvalRequestedMsg struct{}

	// sessionChangedMsg carries the UID of the active session, set on the
	// first run and whenever /resume swaps sessions.
	sessionChangedMsg struct{ uid string }

	// modelChangedMsg carries the provider and model selected via /model so
	// the status line can be updated mid-session.
	modelChangedMsg struct{ provider, model, UID string }

	// effortChangedMsg carries the level /effort picked to the header.
	effortChangedMsg struct{ level string }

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
	if !c.visible || y != c.row {
		return ""
	}

	for _, opt := range c.opts {
		if x >= opt.start && x < opt.end {
			return opt.answer
		}
	}

	return ""
}

// ---------------------------------------------------------------------------
// Update
// ---------------------------------------------------------------------------

func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {

	case tea.KeyMsg:
		return m.updateKey(msg)

	case tea.MouseMsg:
		return m.updateMouse(msg)

	case tea.WindowSizeMsg:
		m.height = msg.Height
		m.width = msg.Width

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
			_ = clipboard.WriteAll(text)
		}

	case "enter":
		return m.submit()

	// Keyboard scroll: mouse reporting (and with it the wheel) is off
	// outside approval prompts, so history needs keys.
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

	case msg.Action == tea.MouseActionMotion:
		m.hovered = ""
		if m.pendingApproval {
			m.hovered = optionAt(m.clicks, msg.X, msg.Y)
		}

	case msg.Action == tea.MouseActionPress && msg.Button == tea.MouseButtonLeft && m.pendingApproval:
		if answer := optionAt(m.clicks, msg.X, msg.Y); answer != "" {
			return m.answerApproval(answer)
		}
	}

	return m, nil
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
