package tui

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/shtmthw/optine/internal/approval"
	"github.com/shtmthw/optine/internal/harnessSession"
	"github.com/shtmthw/optine/internal/harnessTools"
	"github.com/shtmthw/optine/internal/slashCommands"
)

// hostileMessages is a conversation full of what breaks layouts: wide
// characters, escape sequences, carriage returns, tabs and long words.
func hostileMessages() []Message {
	wide := strings.Repeat("日本語のテキスト🚀", 12)
	return []Message{
		{Role: roleUser, Content: wide},
		{Role: roleAgent, Content: "# " + wide + "\n\n- " + wide + "\n  - `" + wide + "`\n\n| 名前 | b |\n|---|---|\n| りんご | " + wide + " |\n\n```\n\t" + wide + "\n```\n> " + wide},
		{Role: roleToolCall, Content: `tool call: bash {"command":"echo \u001b[2J\thi ` + wide + `"}`},
		{Role: roleToolResult, Content: "\x1b[31mred\x1b[0m \x1b[2J\x1b[H\x1b]0;title\x07 10%\r100%\r\n" + wide + "\n[exit code 1]"},
		{Role: roleToolCall, Content: `tool call: read_file {"path":"/w/` + wide + `"}`},
		{Role: roleToolResult, Content: "a\tb\r\n\x1b[41m" + wide},
		{Role: roleToolResult, Content: harnessTools.FormatEditResult("/w/a", "/w", "a", 1, 2, 1, 9, 9, wide+"\n", "\x1b[8mhidden\n"+wide+"\n")},
		{Role: roleReview, Review: &ReviewBlock{Title: "a\x1b[2J", Meta: wide, Risk: wide, Diff: []string{"@@ -3 +3,2 @@", "-" + wide, "+x\rharmless", "+" + wide}}},
		{Role: roleReview, Review: &ReviewBlock{Rule: true, Title: "Secure Mode review", Meta: wide, Notes: []string{wide}, Rows: []ReviewRow{{Kind: "added", Text: wide, Risk: "risky"}}}},
		{Role: roleError, Content: "HTTP 500 \x1b[31m" + wide},
	}
}

// No frame is wider or taller than the screen, and none carries a control
// character from outside optine to the terminal.
func TestFramesFitTheScreen(t *testing.T) {
	models := []string{"kimi-k2", strings.Repeat("a-long-model-name/", 6), "日本語" + strings.Repeat("モデル", 20)}
	turns := []harnessSession.UserTurn{{Number: 1, Content: strings.Repeat("日本語", 40)}, {Number: 2, Content: "\x1b[2Jx"}}

	for _, size := range [][2]int{{160, 50}, {100, 30}, {99, 24}, {80, 24}, {50, 16}, {32, 12}, {24, 8}} {
		w, h := size[0], size[1]
		base := func() Model {
			m := newTestModelAt(w, h)
			m.palette.commands = slashCommands.ForMode(slashCommands.LocalSession, false)
			return m
		}
		pick := func(open pickerOpenMsg) Model {
			open.result = make(chan string, 1)
			m, _ := update(base(), open)
			return m
		}
		ask := modelWithMessages(base(), hostileMessages()...)
		ask.busy = true
		ask, _ = update(ask, approvalRequestedMsg{question: "Accept or reject \x1b[2J" + strings.Repeat("長い名前", 20) + "?", choices: []approval.Choice{
			{Key: "e", Label: "[e] decide each"}, {Key: "b", Label: "[b] accept the 2 plain files"}, {Key: "c", Label: "[c] cancel"}}})

		cases := map[string]Model{
			"conversation": modelWithMessages(base(), hostileMessages()...),
			"approval":     ask,
			"palette":      driveModel(base(), "/"),
			"help":         driveModel(base(), "/help", "enter"),
			"wide input":   driveModel(base(), strings.Repeat("日本語", 40), "left", "left"),
			"models":       pick(pickerOpenMsg{kind: pickerModel, choices: models}),
			"wide query":   driveModel(pick(pickerOpenMsg{kind: pickerModel, choices: models}), strings.Repeat("日", 60)),
			"sessions":     pick(pickerOpenMsg{kind: pickerSession, metas: benchMetas(12)}),
			"rewind":       pick(pickerOpenMsg{kind: pickerRewind, turns: turns}),
		}
		for name, m := range cases {
			frame := strings.Split(m.View(), "\n")
			if len(frame) > h {
				t.Errorf("%s at %dx%d: %d rows", name, w, h, len(frame))
			}
			lines := frame
			if !m.picker.active() {
				static, live, _, _ := m.historyLines() // the whole conversation, not just the screen
				lines = append(append(append([]string{}, static...), live...), frame...)
			}
			for _, l := range lines {
				if cellWidth(l) > w {
					t.Errorf("%s at %dx%d: row of %d cells: %q", name, w, h, cellWidth(l), plainText(l))
					break
				}
				if strings.IndexFunc(plainText(l), isControl) >= 0 {
					t.Errorf("%s at %dx%d: control character in %q", name, w, h, plainText(l))
					break
				}
			}
		}
	}
}

func TestCleanOutputAndShowControls(t *testing.T) {
	for in, want := range map[string]string{
		"plain\ttext\n":                  "plain\ttext\n",
		"\x1b[1;32mok\x1b[0m done":       "ok done",
		"10%\r50%\r100%\nnext":           "100%\nnext",
		"windows\r\nlines\r\n":           "windows\nlines\n",
		"\x1b[2J\x1b[Hx\x07\x1b]0;t\x07": "x",
	} {
		if got := cleanOutput(in); got != want {
			t.Errorf("cleanOutput(%q) = %q, want %q", in, got, want)
		}
	}

	if got := showControls("a\r\nb\x1b[8mc\rd\x7f"); got != "a\nb␛[8mc␍d␡" {
		t.Errorf("showControls = %q", got)
	}
}

// A diff must show all of a staged line: text before a carriage return or
// inside an escape sequence would otherwise be hidden from the reviewer.
func TestReviewHidesNothing(t *testing.T) {
	out, _ := renderReviewAt(&ReviewBlock{Title: "a.sh", Diff: []string{"@@ -1 +1 @@", "-x", "+rm -rf ~\rharmless", "+\x1b]0;evil\x07"}}, 120, false)
	for _, want := range []string{"rm -rf ~␍harmless", "␛]0;evil␇"} {
		if !strings.Contains(plainText(out), want) {
			t.Fatalf("diff does not show %q:\n%s", want, plainText(out))
		}
	}
}

func TestInlineSpacingFollowsTheSource(t *testing.T) {
	for _, tc := range []string{
		"run `a b`, then (`c`) and **N**ote.",
		"strips `$` and `,` before",
		"a**b***c* d",
	} {
		want := strings.NewReplacer("`", "", "*", "").Replace(tc)
		if got := plainText(renderAgentContent(tc, 80)); got != want {
			t.Errorf("%q drawn as %q, want %q", tc, got, want)
		}
	}

	// The fill of a code span ends where the code does.
	if got := renderAgentContent("`ls` now", 80); strings.Contains(got, "ls ") || !strings.Contains(plainText(got), "ls now") {
		t.Errorf("code span fill covers the space after it: %q", got)
	}

	// Punctuation never wraps away from the word it touches.
	if got := plainText(renderAgentContent("aaaaaaaaaaaaaa `bbbbb`.", 20)); got != "aaaaaaaaaaaaaa\nbbbbb." {
		t.Errorf("wrapped as %q", got)
	}
}

func TestListsHeadingsAndRules(t *testing.T) {
	got := plainText(renderAgentContent("- one two three four five\n  - nested\n10. ten\n#!/bin/sh\n#tag\n## Title\n---\n", 20))
	want := "• one two three four\n  five\n  • nested\n10. ten\n#!/bin/sh\n#tag\nTitle\n" + strings.Repeat("─", 20)
	if got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestBashExitCodeIsColored(t *testing.T) {
	call := toolCall{name: "bash"}
	for result, style := range map[string]string{
		"out\n[exit code 0]": exitOKStyle.Render("[exit code 0]"),
		"out\n[exit code 2]": exitFailStyle.Render("[exit code 2]"),
	} {
		if got := renderToolBody(call, result, 40); !strings.Contains(got, style) {
			t.Errorf("%q drawn as %q", result, got)
		}
	}
}

// Output arriving while the user reads further up leaves that text in place.
func TestScrolledViewStaysPutWhenLinesArrive(t *testing.T) {
	m := newTestModelAt(80, 12)
	for i := range 20 {
		m.messages = append(m.messages, Message{Role: roleAgent, Content: fmt.Sprintf("line %d", i)})
	}
	m.busy = true
	_ = m.View()
	m, _ = update(m, keyMsg("pgup"))
	top := func(m Model) []string { return strings.Split(m.View(), "\n")[:10] }
	before := top(m)

	m, _ = update(m, logLineMsg{text: "one\ntwo\nthree"})
	m, _ = update(m, transcriptEventMsg{role: roleAgent, content: "a reply"})
	m, _ = update(m, agentFinishedMsg{response: "done"})
	if after := top(m); strings.Join(after, "\n") != strings.Join(before, "\n") {
		t.Fatalf("the text moved:\n%s\n---\n%s", strings.Join(before, "\n"), strings.Join(after, "\n"))
	}
	if !strings.Contains(plainText(m.renderPrompt()), "more below") {
		t.Fatalf("the prompt should say there is more below: %q", plainText(m.renderPrompt()))
	}

	// At the bottom the view follows new output.
	m, _ = update(m, keyMsg("pgdown"))
	for m.scroll > 0 {
		m, _ = update(m, keyMsg("pgdown"))
	}
	m, _ = update(m, logLineMsg{text: "the newest line"})
	if !strings.Contains(m.View(), "the newest line") {
		t.Fatal("the view should follow new output at the bottom")
	}
}

// Buttons that do not fit one row wrap, and each stays clickable.
func TestApprovalButtonsWrap(t *testing.T) {
	choices := []approval.Choice{{Key: "e", Label: "[e] decide each"}, {Key: "b", Label: "[b] accept the 2 plain files"}, {Key: "c", Label: "[c] cancel"}}
	for _, width := range []int{100, 50, 34, 20} {
		m := newTestModelAt(width, 30)
		m.busy = true
		m, _ = update(m, approvalRequestedMsg{question: "Decide?", choices: choices})
		_ = m.View()
		if len(m.clicks.opts) != len(choices) {
			t.Fatalf("width %d: %d buttons on screen", width, len(m.clicks.opts))
		}
		for _, c := range choices {
			x, y := cellOf(t, m, "["+c.Key+"]")
			if got := optionAt(m.clicks, x, y); got != c.Key {
				t.Errorf("width %d: a click on [%s] answers %q", width, c.Key, got)
			}
		}
	}
}

// Nothing is "thinking" while the run waits for the user's answer.
func TestNoSpinnerDuringApproval(t *testing.T) {
	m := newTestModelAt(80, 24)
	m.busy = true
	m, _ = update(m, approvalRequestedMsg{})
	if strings.Contains(m.View(), "thinking...") {
		t.Fatal("the spinner should pause while an approval is pending")
	}
	m.runCancel = func() {}
	m, _ = update(m, keyMsg("esc"))
	if !strings.Contains(plainText(m.View()), escHint) {
		t.Fatal("the esc hint should still show")
	}
}

// Every letter searches; j and k used to move the list instead, so models
// such as kimi could not be typed.
func TestPickerSearchTakesEveryLetter(t *testing.T) {
	m, _ := update(newTestModelAt(80, 24), pickerOpenMsg{kind: pickerModel, choices: []string{"qwen3", "kimi-k2", "jamba"}, result: make(chan string, 1)})
	if got := driveModel(m, "k").picker.choices(); len(got) != 1 || got[0] != "kimi-k2" {
		t.Fatalf("k matches %q", got)
	}
	if got := driveModel(m, "ja").picker.choices(); len(got) != 1 || got[0] != "jamba" {
		t.Fatalf("ja matches %q", got)
	}
}

// Clicks and enter pick the row they appear to, also on short screens and
// after the wheel moved the list.
func TestPickerRowsMatchTheScreen(t *testing.T) {
	for _, height := range []int{40, 17, 12, 9, 7} {
		result := make(chan string, 1)
		var choices []string
		for i := range 30 {
			choices = append(choices, fmt.Sprintf("model-%02d", i))
		}
		m, _ := update(newTestModelAt(80, height), pickerOpenMsg{kind: pickerModel, choices: choices, result: result})
		m, _ = update(m, tea.MouseMsg{Button: tea.MouseButtonWheelDown, Action: tea.MouseActionPress})
		m, _ = update(m, tea.MouseMsg{Button: tea.MouseButtonWheelDown, Action: tea.MouseActionPress})

		selected := choices[m.picker.cursor]
		x, y := cellOf(t, m, "> "+selected) // fails when it is off screen
		m, _ = mouse(m, tea.MouseActionPress, x+3, y)
		if got := <-result; got != selected || m.picker.active() {
			t.Fatalf("height %d: clicked %q, got %q", height, selected, got)
		}
	}
}

// A button let go outside the window is only noticed at the next motion.
func TestSelectionEndsWhenReleaseWasMissed(t *testing.T) {
	copied := catchCopies(t)
	m := chatModel()
	x, y := cellOf(t, m, "hello world")
	m, _ = mouse(m, tea.MouseActionPress, x, y)
	m, _ = mouse(m, tea.MouseActionMotion, x+4, y)
	m, _ = update(m, tea.MouseMsg{X: x + 9, Y: y, Action: tea.MouseActionMotion, Button: tea.MouseButtonNone})
	if m.selecting || len(*copied) != 1 || (*copied)[0] != "hello" {
		t.Fatalf("selecting=%v copied=%q", m.selecting, *copied)
	}
}

// The cache reuses each message's render; whatever happens to the
// conversation, the frame must equal one drawn from scratch.
func TestRenderCacheAfterRandomChanges(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	m := newTestModelAt(100, 30)
	pool := append(hostileMessages(),
		Message{Role: roleToolCall, Content: `tool call: web_search {"query":"x"}`},
		Message{Role: roleToolCall, Content: `tool call: edit_file {"path":"a"}`},
		Message{Role: roleToolResult, Content: "result"},
	)

	for step := range 100 {
		switch n := len(m.messages); {
		case n > 0 && rng.Intn(5) == 0:
			i := rng.Intn(n)
			m.messages = append(append([]Message{}, m.messages[:i]...), m.messages[i+1:]...)
		case n > 0 && rng.Intn(5) == 0:
			m.messages[rng.Intn(n)].Content += "\nmore"
		case rng.Intn(20) == 0:
			m.width = 60 + rng.Intn(60)
		default:
			m.messages = append(m.messages, pool[rng.Intn(len(pool))])
		}
		m.cache.invalidate()

		static, _, _, _ := m.historyLines()
		cold := &renderCache{}
		cold.rebuild(m)
		if strings.Join(static, "\n") != strings.Join(cold.lines, "\n") || fmt.Sprint(m.cache.expanders) != fmt.Sprint(cold.expanders) {
			t.Fatalf("step %d: the cached history differs from a fresh one", step)
		}
	}
}

// On a terminal wider than the art but not than its margin, the banner used
// to wrap and break the logo.
func TestBannerLogoFitsItsMargin(t *testing.T) {
	for width := logoWidth - 1; width <= logoWidth+3; width++ {
		for _, l := range strings.Split(Banner(width, nil), "\n") {
			if strings.Contains(l, "█") && cellWidth(l) > width {
				t.Fatalf("logo row is %d cells at width %d", cellWidth(l), width)
			}
		}
	}
}

// A pasted API key is longer than the row; the cursor stays on it.
func TestSecretInputFitsTheRow(t *testing.T) {
	var m tea.Model = secretModel{label: "OpenAI API key"}
	m, _ = m.Update(tea.WindowSizeMsg{Width: 60, Height: 20})
	m = drive(m, strings.Repeat("k", 164))
	row, _, _ := strings.Cut(m.View(), "\n")
	if cellWidth(row) != 60 || !strings.HasSuffix(row, cursorGlyph) {
		t.Fatalf("row of %d cells: %q", cellWidth(row), plainText(row))
	}
}
