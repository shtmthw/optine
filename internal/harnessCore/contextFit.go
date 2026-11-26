package harnessCore

import (
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"github.com/mattthew/optine/internal/harnessSession"
)

// ErrContextFull means a request could not be made to fit the context window.
var ErrContextFull = errors.New("the conversation no longer fits the model's context window, even after compacting it and clearing this run's older tool results; /rewind to before a large message or start a new session")

// ErrContextLength matches a provider error saying a request was too long.
var ErrContextLength = errors.New("request exceeds the model's context window")

// contextLengthPhrases are how vLLM, OpenRouter, OpenAI-style APIs and Ollama
// word a request that is too long, lowercased.
var contextLengthPhrases = []string{
	"maximum context length",
	"context_length_exceeded",
	"context length",
	"context window",
	"prompt is too long",
	"too many tokens",
}

func isContextLengthError(status int, detail string) bool {
	if status < http.StatusBadRequest {
		return false
	}

	detail = strings.ToLower(detail)
	for _, phrase := range contextLengthPhrases {
		if strings.Contains(detail, phrase) {
			return true
		}
	}

	return false
}

// maxContextRetries caps the resends after context-length rejections per run.
const maxContextRetries = 8

// contextFitter keeps a run's requests inside the context window. Before each
// request that would fill three quarters of it, it compacts as many times as
// it can, then clears the run's older tool results, oldest first. A request
// that still leaves under a tenth of the window for the reply is not sent,
// except the run's first: the estimate can be wrong, and the provider's own
// rejection is handled by afterRejection.
type contextFitter struct {
	sess    *harnessSession.Session
	compact CompactFunc

	// compactDone is set on the first refused or failed compaction. The
	// cutoff cannot move again within a run, so no more are tried.
	compactDone bool

	sent    int
	retries int
}

func newContextFitter(sess *harnessSession.Session, compact CompactFunc) *contextFitter {
	return &contextFitter{sess: sess, compact: compact}
}

// beforeRequest shrinks the session until the next request fits, or returns
// ErrContextFull.
func (f *contextFitter) beforeRequest() error {
	for f.nearlyFull() && f.shrink() {
	}

	if f.sent > 0 && f.sess.WouldOverflow() {
		return ErrContextFull
	}

	f.sent++

	return nil
}

// afterRejection shrinks the session at least once after the provider rejected
// a request as too long, and reports whether to send it again.
func (f *contextFitter) afterRejection() bool {
	if f.retries >= maxContextRetries || !f.shrink() {
		return false
	}
	f.retries++

	for f.nearlyFull() && f.shrink() {
	}

	return true
}

// tooLong handles a request error: for a context-length rejection it reports
// whether to retry, or the error to end the run with. Other errors are left to
// the caller.
func (f *contextFitter) tooLong(err error) (retry bool, end error) {
	if !errors.Is(err, ErrContextLength) {
		return false, nil
	}
	if f.afterRejection() {
		return true, nil
	}

	return false, fmt.Errorf("%w (%w)", ErrContextFull, err)
}

func (f *contextFitter) nearlyFull() bool {
	full, err := f.sess.NearlyFull()

	return err == nil && full
}

// shrink compacts once, or clears one older tool result once compaction is
// done. It reports false when neither is possible.
func (f *contextFitter) shrink() bool {
	if f.compact != nil && !f.compactDone {
		if f.compact() {
			return true
		}
		f.compactDone = true
	}

	return clearOldestToolResult(f.sess)
}

const clearedNote = "[output of %s cleared to save context; the full output is saved at %s: read it with read_file, or grep it with bash, if it is needed again]"

// minClearable is about the size of the note that replaces a cleared result.
const minClearable = 600

var savedOutputRe = regexp.MustCompile(`The full output is saved at (.+?): read it with`)

// clearOldestToolResult replaces the current run's oldest tool result with a
// note naming the file that holds it, saving it first if needed. The latest
// response's results are kept, and a result that cannot be saved is never
// cleared.
func clearOldestToolResult(sess *harnessSession.Session) bool {
	runStart := -1
	for i := len(sess.Messages) - 1; i >= 0; i-- {
		if harnessSession.IsUserTurn(sess.Messages[i]) {
			runStart = i
			break
		}
	}
	if runStart < 0 {
		return false
	}

	latest := -1
	for i := len(sess.Messages) - 1; i > runStart; i-- {
		if sess.Messages[i].Role == "assistant" {
			latest = i
			break
		}
	}

	for i := runStart + 1; i < latest; i++ {
		msg := &sess.Messages[i]
		if !isToolResult(*msg) || len(msg.Content) < minClearable || strings.HasPrefix(msg.Content, "[output of ") {
			continue
		}

		tool := toolNameOf(sess.Messages[:i], *msg)

		path := ""
		if m := savedOutputRe.FindStringSubmatch(msg.Content); m != nil {
			path = m[1]
		} else {
			saved, err := saveToolOutput(sess, tool, msg.Content)
			if err != nil {
				continue
			}
			path = saved
		}

		msg.Content = fmt.Sprintf(clearedNote, toolLabel(tool), path)

		return true
	}

	return false
}

func isToolResult(msg harnessSession.Message) bool {
	return msg.Role == "tool" || msg.Kind == harnessSession.KindToolResult
}

// toolNameOf names the tool a result answers: an envelope result carries it, a
// native one is matched to its call by ID.
func toolNameOf(before []harnessSession.Message, result harnessSession.Message) string {
	if result.Tool != "" {
		return result.Tool
	}

	for i := len(before) - 1; i >= 0; i-- {
		for _, call := range before[i].ToolCalls {
			if call.ID == result.ToolCallID {
				return call.Name
			}
		}
	}

	return ""
}
