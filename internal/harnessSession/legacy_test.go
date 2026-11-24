package harnessSession

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// legacyMessages classifies messages the way Load does for a file saved
// before message kinds.
func legacyMessages(msgs []Message) []Message {
	out := append([]Message(nil), msgs...)
	classifyLegacy(out)
	return out
}

// newHistory is rewindHistory as the harness stores it now.
func newHistory() []Message {
	return []Message{
		{Role: "user", Content: "first"},
		EnvelopeReply(`{"type":"tool_call","tool":"bash","arguments":{}}`),
		EnvelopeToolResult("bash", "ok"),
		RetryNotice(envelopeRetryPrefix + " try again"),
		EnvelopeReply(`{"type":"final_answer","content":"done"}`),
		{Role: "user", Content: "second"},
		{Role: "user", Kind: KindInterrupt, Content: InterruptedNotice},
		{Role: "user", Content: "third"},
		EnvelopeReply(`{"type":"final_answer","content":"bye"}`),
	}
}

// An old history comes out of classification exactly as the harness would
// store it today, wrapper text and all, so every rule written against kinds
// holds for old sessions too.
func TestLegacyHistoryClassifiesAsNewHistory(t *testing.T) {
	got, want := rewindHistory(), newHistory()
	if len(got) != len(want) {
		t.Fatalf("got %d messages, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i].Role != want[i].Role || got[i].Kind != want[i].Kind || got[i].Content != want[i].Content || got[i].Tool != want[i].Tool {
			t.Fatalf("message %d = %+v, want %+v", i, got[i], want[i])
		}
	}

	// The model reads the classified tool result exactly as it was stored.
	if text := got[2].Text(); text != "TOOL_RESULT\ntool: bash\n\nresult:\nok\n\n"+envelopeResultFooter {
		t.Fatalf("Text() = %q", text)
	}
}

// In the new format nothing is read off a message's text: a user who types
// what looks like harness plumbing is still a user, both as a turn and on
// screen.
func TestTypedPlumbingTextIsStillAUserTurn(t *testing.T) {
	sess := &Session{}
	for _, text := range []string{
		nativeRetryPrefix + " is a funny thing to type",
		"TOOL_RESULT\ntool: bash\n\nresult:\nhi",
		InterruptedNotice,
	} {
		sess.AppendUser(text)
	}

	if n := len(sess.UserTurns()); n != 3 {
		t.Fatalf("UserTurns = %d, want all 3 typed messages", n)
	}
	for _, e := range sess.Transcript() {
		if e.Role != TranscriptUser {
			t.Fatalf("transcript entry %+v is not shown as the user's", e)
		}
	}
}

// A harness note reaches the model but is not one of the user's messages: it
// leaves the count (and so snapshot numbering and /rewind) alone and shows as
// an event.
func TestAppendNoteIsNotAUserTurn(t *testing.T) {
	sess := &Session{}
	sess.AppendUser("change it")
	sess.AppendNote("User has:\nReverted: a.txt\n")

	if sess.TotalUserMessages != 1 || len(sess.UserTurns()) != 1 {
		t.Fatalf("count = %d, turns = %d, want 1 and 1", sess.TotalUserMessages, len(sess.UserTurns()))
	}
	if sent := sess.ModelMessages(); sent[len(sent)-1].Kind != KindNote {
		t.Fatalf("the model is not sent the note: %+v", sent)
	}
	entries := sess.Transcript()
	if last := entries[len(entries)-1]; last.Role != TranscriptEvent || !strings.Contains(last.Content, "Reverted: a.txt") {
		t.Fatalf("note shows as %+v, want an event", last)
	}
}

// Load classifies a file saved before message kinds once, and saves it back
// in the new format; a new file is read as written.
func TestLoadClassifiesOldFilesOnce(t *testing.T) {
	dir := stubSessionsDir(t)

	memory := ""
	crawlers := []string{"searxng"}
	stubSystemInputs(t, "/tmp/memory.md", &memory, &crawlers)

	old := sessionFile{
		UID:      "old",
		Kind:     Envelope,
		Provider: "Ollama",
		Model:    "m",
		RunCount: 1,
		Messages: []Message{
			{Role: "user", Content: "hi"},
			{Role: "assistant", Content: `{"type":"tool_call","tool":"bash","arguments":{"command":"ls"}}`},
			{Role: "user", Content: "TOOL_RESULT\ntool: bash\n\nresult:\nfile.go\n\n" + envelopeResultFooter},
			{Role: "user", Content: envelopeRetryPrefix + " again"},
		},
	}
	data, err := json.Marshal(old)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "old.json"), data, 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}

	loaded, err := Load("old")
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	kinds := []MessageKind{KindPlain, KindEnvelope, KindToolResult, KindRetry}
	for i, want := range kinds {
		if loaded.Messages[i].Kind != want {
			t.Fatalf("message %d kind = %q, want %q", i, loaded.Messages[i].Kind, want)
		}
	}
	if r := loaded.Messages[2]; r.Tool != "bash" || r.Content != "file.go" {
		t.Fatalf("tool result = %+v, want the bare bash result", r)
	}

	if err := Commit(loaded); err != nil {
		t.Fatalf("commit: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "old.json"))
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if !strings.Contains(string(raw), `"version": 2`) || !strings.Contains(string(raw), `"kind": "tool_result"`) {
		t.Fatalf("resaved file is not in the new format: %s", raw)
	}

	// A new file is never run through the text rules: a user message that
	// reads like a tool result stays the user's.
	loaded.AppendUser("TOOL_RESULT\ntool: bash\n\nresult:\ntyped by the user")
	if err := Commit(loaded); err != nil {
		t.Fatalf("commit: %v", err)
	}
	again, err := Load("old")
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if last := again.Messages[len(again.Messages)-1]; last.Kind != KindPlain {
		t.Fatalf("a typed message in a new file was reclassified: %+v", last)
	}
}
