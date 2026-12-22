package tui

import (
	"fmt"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/shtmthw/optine/internal/harnessSession"
)

func benchmarkModel(messages int) Model {
	m := newTestModelAt(100, 40)
	body := sampleMarkdown()

	m.messages = make([]Message, 0, messages)
	for i := 0; i < messages; i++ {
		role := roleAgent
		if i%2 == 0 {
			role = roleUser
		}
		m.messages = append(m.messages, Message{
			Role:    role,
			Content: fmt.Sprintf("message %d\n\n%s", i, body),
		})
	}
	m.clicks = &clickTargets{}

	return m
}

func BenchmarkViewModelTyping(b *testing.B) {
	for _, messages := range []int{10, 200} {
		b.Run(fmt.Sprintf("%d_messages", messages), func(b *testing.B) {
			m := benchmarkModel(messages)
			m, _ = update(m, tea.WindowSizeMsg{Width: 100, Height: 40})
			_ = m.View() // warm the render cache, like the first frame
			b.ReportAllocs()
			b.ResetTimer()

			var view string

			for i := 0; i < b.N; i++ {
				m.input = strings.Repeat("x", i%80)
				m.cursor = len([]rune(m.input))
				view = m.View()
			}

			_ = view
		})
	}
}

func BenchmarkViewBusyTick(b *testing.B) {
	m := benchmarkModel(200)
	m.busy = true
	_ = m.View()
	b.ReportAllocs()
	b.ResetTimer()

	var view string

	for i := 0; i < b.N; i++ {
		m.spinnerFrame = i % len(spinnerFrames)
		view = m.View()
	}

	_ = view
}

func BenchmarkViewApprovalHover(b *testing.B) {
	m := benchmarkModel(200)
	m.busy = true
	m.pendingApproval = true
	_ = m.View()
	b.ReportAllocs()
	b.ResetTimer()

	var view string

	for i := 0; i < b.N; i++ {
		m.hovered = []string{"", "y", "a", "n"}[i%4]
		view = m.View()
	}

	_ = view
}

// BenchmarkViewSessionPicker draws the /resume picker over many saved
// sessions, the frame redrawn on every key while it is open.
func BenchmarkViewSessionPicker(b *testing.B) {
	m := newTestModelAt(120, 40)
	next, _ := m.Update(pickerOpenMsg{kind: pickerSession, metas: benchMetas(300), result: make(chan string, 1)})
	m = next.(Model)
	b.ReportAllocs()
	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		_ = m.View()
	}
}

// benchMetas returns n saved sessions.
func benchMetas(n int) []harnessSession.Meta {
	metas := make([]harnessSession.Meta, n)
	for i := range metas {
		metas[i] = harnessSession.Meta{UID: fmt.Sprintf("20260102T030400Z-%08x", i), Model: "qwen3:8b", TotalUserMessages: i, UpdatedAt: time.Unix(int64(i)*3600, 0).UTC()}
	}

	return metas
}

// BenchmarkAppendMessage adds one message to a long conversation, which is
// what every tool call and reply of a run does.
func BenchmarkAppendMessage(b *testing.B) {
	base := benchmarkModel(200)
	_ = base.View()
	b.ReportAllocs()
	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		m, _ := update(base, logLineMsg{text: "a new line " + fmt.Sprint(i)})
		_ = m.View()
	}
}
