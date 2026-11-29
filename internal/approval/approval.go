// Package approval carries the "a human answer is needed" signal from the
// harness to the active interface. With no interface attached it is a no-op.
package approval

import "sync"

// Listener is notified once per approval prompt. It must not block.
type Listener interface {
	ApprovalRequested()
}

// Choice is one answer button of an approval prompt: the key the harness
// reads back and the label the interface shows, e.g. {"y", "[y] once"}.
type Choice struct {
	Key   string
	Label string
}

var (
	mu       sync.RWMutex
	listener Listener
	choices  []Choice // buttons of the current prompt; nil means the default ones
	question string   // the current prompt's question; "" means the default title
)

// Set registers the listener; nil clears it.
func Set(l Listener) {
	mu.Lock()
	defer mu.Unlock()
	listener = l
}

// Notify fires the registered listener, if any, for a prompt with the
// default buttons. Never blocks the caller.
func Notify() {
	NotifyChoices("", nil)
}

// NotifyChoices is Notify for a prompt with its own question and buttons.
// The listener reads them back with Question and Choices.
func NotifyChoices(q string, c []Choice) {
	mu.Lock()
	choices, question = c, q
	l := listener
	mu.Unlock()

	if l != nil {
		l.ApprovalRequested()
	}
}

// Question returns the question of the prompt last notified.
func Question() string {
	mu.RLock()
	defer mu.RUnlock()

	return question
}

// Attached reports whether an interface listens, so a prompt can be shown
// there instead of printed.
func Attached() bool {
	mu.RLock()
	defer mu.RUnlock()

	return listener != nil
}

// Choices returns the buttons of the prompt last notified; nil means the
// default ones.
func Choices() []Choice {
	mu.RLock()
	defer mu.RUnlock()

	return choices
}
