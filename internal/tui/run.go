package tui

import (
	"bufio"
	"context"
	"errors"
	"io"
	"log"
	"slices"
	"strconv"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/shtmthw/optine/internal/approval"
	"github.com/shtmthw/optine/internal/harnessSession"
	"github.com/shtmthw/optine/internal/provider"
	"github.com/shtmthw/optine/internal/slashCommands"
)

// Run launches the Bubble Tea front-end for the agent interface.
//
// While the TUI is up, everything the agent harness used to print through
// log.Println (provider replies, tool call requests, approval prompts, ...)
// is forwarded into the TUI, and approval answers typed by the user are
// handed back to the harness through the shared reader.
var activeProgram *tea.Program
var activePickerResult chan string

// ErrQuit is returned by Run when the user left with /quit, meaning optine
// should exit rather than return to the launcher prompt.
var ErrQuit = errors.New("quit requested")

// Run launches the agent interface. commands are the slash commands this
// session offers; they feed the "/" palette and /help. effort is the
// session's /effort level for the header ("" or "default" shows none).
func Run(provider string, modelName string, workdir string, sessionUID string, effort string, resume []Message, commands []slashCommands.Command, agent AgentFunc) error {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	approvalCh := make(chan string)

	// done is closed when the TUI exits, so an approval prompt that is
	// still blocked in the harness' ReadString sees EOF and fails closed
	// instead of hanging the agent goroutine forever. Nothing is ever sent
	// on it: closing it can never race a sender the way closing approvalCh
	// (which sendApproval still pushes to) would.
	doneCh := make(chan struct{})
	reader := bufio.NewReader(newLineSource(approvalCh, doneCh))

	model := New(ctx, provider, modelName, workdir, resume, agent, reader, approvalCh)
	model.palette.commands = commands
	model.secureStaged = currentSecure()
	// Show the session's UID from the first frame; a resumed session already
	// has one before any message is sent.
	model.sessionUID = sessionUID
	model.effort = effort

	program := tea.NewProgram(
		model,
		tea.WithAltScreen(),
		// Motion is reported with no button down too, so buttons, pickers
		// and the command palette can highlight what is under the mouse.
		tea.WithMouseAllMotion(),
	)

	activeProgram = program

	// The harness asks for a human answer; route that to the program. This
	// replaces an old substring match on the log text ("Allow?"), which
	// welded three packages to one string inside a prompt message.
	approval.Set(approvalListener{p: program})

	// The active session's UID is shown under the title and follows /resume.
	harnessSession.OnActiveSession = func(uid string) {
		program.Send(sessionChangedMsg{uid: uid})
	}

	harnessSession.SetDisplayEventListener(func(event harnessSession.DisplayEvent) {
		role := string(event.Role)
		if event.Role == harnessSession.TranscriptAssistant {
			role = roleAgent
		}
		program.Send(transcriptEventMsg{role: role, content: event.Content})
	})

	// Mirror the old stdout/log behaviour inside the TUI without touching
	// the harness loop itself.
	oldOutput := log.Writer()
	oldFlags := log.Flags()
	log.SetOutput(&tuiLogSink{p: program})
	log.SetFlags(0)

	defer func() {
		log.SetOutput(oldOutput)
		log.SetFlags(oldFlags)
		close(doneCh)
		approval.Set(nil)
		harnessSession.OnActiveSession = nil
		harnessSession.SetDisplayEventListener(nil)
		if activePickerResult != nil {
			select {
			case activePickerResult <- "":
			default:
			}
			activePickerResult = nil
		}
		activeProgram = nil
	}()

	final, err := program.Run()
	cancel()
	if err != nil {
		return err
	}

	if fm, ok := final.(Model); ok && fm.quitRequested {
		return ErrQuit
	}

	return nil
}

// approvalListener is the TUI's side of internal/approval.
type approvalListener struct {
	p *tea.Program
}

func (a approvalListener) ApprovalRequested() {
	a.p.Send(approvalRequestedMsg{question: approval.Question(), choices: approval.Choices()})
}

// tuiLogSink forwards log lines into the Bubble Tea program as messages
// instead of writing to stdout. It is only a display bridge: the approval
// signal travels through internal/approval, not through this text.
type tuiLogSink struct {
	p *tea.Program
}

func (s *tuiLogSink) Write(b []byte) (int, error) {
	text := strings.TrimRight(string(b), "\n")

	if text != "" {
		s.p.Send(logLineMsg{text: text})
	}

	return len(b), nil
}

// lineSource adapts a channel of user-typed lines into an io.Reader, so the
// harness' bufio.Reader.ReadString calls can be answered from the TUI. The
// done channel is closed on TUI exit; a read then returns EOF rather than
// waiting for an answer that can never arrive.
type lineSource struct {
	ch   <-chan string
	done <-chan struct{}
	rest []byte
}

func newLineSource(ch <-chan string, done <-chan struct{}) *lineSource {
	return &lineSource{ch: ch, done: done}
}

func (l *lineSource) Read(p []byte) (int, error) {
	if len(l.rest) == 0 {
		var line string
		var ok bool

		select {
		case line, ok = <-l.ch:
			if !ok {
				return 0, io.EOF
			}

		case <-l.done:
			// The TUI is gone; nobody will answer, so fail closed.
			return 0, io.EOF
		}

		if !strings.HasSuffix(line, "\n") {
			line += "\n"
		}

		l.rest = []byte(line)
	}

	n := copy(p, l.rest)
	l.rest = l.rest[n:]

	return n, nil
}

// pick opens the picker in the active TUI and blocks until the user selects
// a row or cancels. It returns "" when cancelled or when no TUI is running.
func pick(msg pickerOpenMsg) string {
	prog := activeProgram
	if prog == nil {
		return ""
	}

	result := make(chan string, 1)
	msg.result = result
	prog.Send(msg)

	return <-result
}

// PickModel opens the interactive model picker in the active TUI and blocks
// until the user selects a model or cancels. It returns the selected model ID
// and whether that model supports tool calling. A cancelled, empty, or
// unavailable selection returns ("", false).
func PickModel(models []string) (string, bool) {
	if len(models) == 0 {
		return "", false
	}

	selected := pick(pickerOpenMsg{kind: pickerModel, choices: models})
	if selected == "" {
		return "", false
	}

	for _, model := range provider.AllOpenrouterModels {
		if model.ID == selected {
			return selected, slices.Contains(model.SupportedParameters, "tools")
		}
	}

	return selected, false
}

// PickSession opens the interactive session picker in the active TUI and blocks
// until the user selects a session or cancels. It returns the selected session
// UID and whether a selection was made. A cancelled or empty selection returns
// ("", false).
func PickSession(sessions []harnessSession.Meta) (string, bool) {
	if len(sessions) == 0 {
		return "", false
	}

	selected := pick(pickerOpenMsg{kind: pickerSession, metas: sessions})

	return selected, selected != ""
}

// PickRewind opens the /rewind picker over the user's messages, listed in the
// order given, and blocks until the user picks one or cancels. It returns the
// picked message and whether one was picked.
func PickRewind(turns []harnessSession.UserTurn) (harnessSession.UserTurn, bool) {
	if len(turns) == 0 {
		return harnessSession.UserTurn{}, false
	}

	if selected := pick(pickerOpenMsg{kind: pickerRewind, turns: turns}); selected != "" {
		for _, turn := range turns {
			if strconv.Itoa(turn.Number) == selected {
				return turn, true
			}
		}
	}

	return harnessSession.UserTurn{}, false
}

// EffortChoice is one /effort picker row: the level it picks, the text shown
// for it, and whether it is the session's current level (marked <current>).
type EffortChoice struct {
	Level   string
	Label   string
	Current bool
}

// PickEffort opens the /effort picker over the given levels, in order, and
// blocks until the user picks one or cancels. It returns the picked level and
// whether one was picked.
func PickEffort(choices []EffortChoice) (string, bool) {
	if len(choices) == 0 {
		return "", false
	}

	levels := make([]string, len(choices))
	labels := make([]string, len(choices))
	current := ""
	for i, c := range choices {
		levels[i], labels[i] = c.Level, c.Label
		if c.Current {
			current = c.Level
		}
	}

	selected := pick(pickerOpenMsg{kind: pickerEffort, choices: levels, labels: labels, current: current})

	return selected, selected != ""
}

// PickOption opens a picker over labelled choices with its own header, and
// blocks until the user picks one or cancels. It returns the picked Level.
func PickOption(header string, choices []EffortChoice) (string, bool) {
	if len(choices) == 0 {
		return "", false
	}

	levels := make([]string, len(choices))
	labels := make([]string, len(choices))
	current := ""
	for i, c := range choices {
		levels[i], labels[i] = c.Level, c.Label
		if c.Current {
			current = c.Level
		}
	}

	selected := pick(pickerOpenMsg{kind: pickerOption, header: header, choices: levels, labels: labels, current: current})

	return selected, selected != ""
}
