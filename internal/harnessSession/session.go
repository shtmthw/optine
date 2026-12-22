package harnessSession

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"strings"
	"time"
)

// Kind selects the provider protocol used by the current run. Stored history
// is provider-neutral, so a session may switch Kind between runs.
type Kind string

const (
	OllamaNative          Kind = "ollama-native"
	OpenAIChatCompletions Kind = "openai-chat-completions"
	OpenAICompatNative    Kind = OpenAIChatCompletions // alias: vLLM/OpenRouter use openai-chat-completions
	OpenAIResponses       Kind = "openai-responses"
	AnthropicMessages     Kind = "anthropic-messages"
	GeminiGenerateContent Kind = "gemini-generate-content"

	Envelope Kind = "envelope"
)

// DefaultContextLimit is used when the provider reports no context window.
const DefaultContextLimit = 8192

// Config describes the run a session is created for.
type Config struct {
	Provider     string
	Model        string
	Directory    string
	Kind         Kind
	ContextLimit int
	MaxTurns     int
	// GitStatus selects the snapshot backend for a new session. Load restores
	// the saved value instead of consulting this field.
	GitStatus bool
	// LocalOnly marks /local sessions, which must never switch to remote
	// (hosted) models via /model. Set once at New, preserved on Load,
	// never rewritten afterward.
	LocalOnly bool
	// ToolCall selects native tool calling for a new session. Load restores the
	// saved value instead of consulting this field.
	ToolCall bool
	// Effort is the reasoning level a new session starts at; /new passes the
	// current one on. Load restores the saved value instead.
	Effort Effort
}

// Message is one conversation turn in provider-neutral form. The system
// prompt lives in Session.SystemPrompt and is prepended by request builders.
// Kind says what the message is (see MessageKind); request builders send
// Text, not Content.
type Message struct {
	Role       string      `json:"role"`
	Kind       MessageKind `json:"kind,omitempty"`
	Content    string      `json:"content"`
	Tool       string      `json:"tool,omitempty"` // KindToolResult: the tool that produced it
	ToolCalls  []ToolCall  `json:"tool_calls,omitempty"`
	ToolCallID string      `json:"tool_call_id,omitempty"`

	// Raw is a reply exactly as Provider (OpenAI or Anthropic) sent it, as a
	// JSON list. It holds the model's reasoning, signed or encrypted by the
	// provider, which only that provider reads and only unchanged. Every
	// other provider is sent the fields above.
	Provider string          `json:"provider,omitempty"`
	Raw      json.RawMessage `json:"raw,omitempty"`
}

// ToolCall is a provider-neutral tool invocation.
type ToolCall struct {
	ID        string         `json:"id,omitempty"`
	Name      string         `json:"name"`
	Arguments map[string]any `json:"arguments,omitempty"`
}

// Compaction is one summary that replaced the start of the transcript for the
// model, and the last user turn it covers. Each one summarizes everything up
// to ThroughTurn (the previous summary plus the turns after it), so it stands
// on its own.
type Compaction struct {
	// Number counts the session's compactions from 1, oldest first.
	Number      int    `json:"number"`
	Summary     string `json:"summary"`
	ThroughTurn int    `json:"throughTurn"`
}

// Session owns one conversation's history and system-prompt cache. Only the
// agent run goroutine appends; display code reads through Transcript().
type Session struct {
	UID       string
	Kind      Kind
	Provider  string
	Model     string
	Directory string
	CreatedAt time.Time
	UpdatedAt time.Time

	ContextLimit int
	MaxTurns     int
	// GitStatus is fixed when the session is created or loaded from disk and
	// selects the snapshot backend for the session's entire lifetime.
	GitStatus bool
	LocalOnly bool
	ToolCall  bool
	// Secure is Secure Mode, set by /sandb and never turned off: bash runs
	// sandboxed and every change is staged for review. SecureFrom is the
	// number of the first message that ran in Secure Mode.
	Secure     bool
	SecureFrom int
	// Compactions lists the session's compactions, oldest first, numbered
	// from 1. The model sees the latest one; the earlier ones stay so a rewind
	// past the latest can fall back to them. Empty means not compacted.
	Compactions       []Compaction
	RunCount          int
	TotalUserMessages int
	LastPromptTokens  int
	// lastPromptChars is the history size LastPromptTokens is for, so it can
	// be scaled to messages appended since. Not saved.
	lastPromptChars int

	// Effort is the /effort level, saved with the session. EffortSupport is
	// what the active model accepts; it is worked out per model and never
	// saved.
	Effort        Effort
	EffortSupport EffortSupport

	SystemPrompt string

	SystemCache systemCache

	// Messages is the whole conversation in provider-neutral form. The system
	// prompt lives in SystemPrompt and is prepended by request builders.
	Messages []Message
}

// OnActiveSession is the UI bridge for the active session UID.
var OnActiveSession func(uid string)

// KindFor maps the provider + tool mode picked at startup onto the loop kind.
func KindFor(provider string, nativeToolCalling bool) Kind {
	if !nativeToolCalling {
		return Envelope
	}

	switch {
	case strings.EqualFold(provider, "OpenAI"):
		return OpenAIResponses
	case strings.EqualFold(provider, "Anthropic"):
		return AnthropicMessages
	}

	if strings.EqualFold(provider, "vLLM") || strings.EqualFold(provider, "Openrouter") {
		return OpenAICompatNative
	}

	return OllamaNative
}

// New builds an in-memory session with its system prompt seeded. The file is
// written on first Commit, so quitting before the first message leaves nothing.
func New(cfg Config) *Session {
	limit := cfg.ContextLimit
	if limit <= 0 {
		limit = DefaultContextLimit
	}

	now := time.Now()
	s := &Session{
		UID:          NewUID(),
		Kind:         cfg.Kind,
		Provider:     cfg.Provider,
		Model:        cfg.Model,
		Directory:    cfg.Directory,
		CreatedAt:    now,
		UpdatedAt:    now,
		ContextLimit: limit,
		MaxTurns:     cfg.MaxTurns,
		GitStatus:    cfg.GitStatus,
		LocalOnly:    cfg.LocalOnly,
		ToolCall:     cfg.ToolCall,
		Effort:       cfg.Effort,
	}

	s.SystemCache = newSystemCache(cfg.MaxTurns, cfg.ToolCall)
	s.SystemPrompt = s.SystemCache.compose()

	return s
}

// BeginRun marks one user-message run. It is called from the run goroutine.
func (s *Session) BeginRun() {
	s.RunCount++
	s.UpdatedAt = time.Now()

	if OnActiveSession != nil {
		OnActiveSession(s.UID)
	}
}

// AppendUser appends the new user message to the shared history.
func (s *Session) AppendUser(content string) {
	s.TotalUserMessages++
	s.Messages = append(s.Messages, Message{Role: "user", Content: content})
}

// InterruptedNotice marks a run the user stopped.
const InterruptedNotice = "[Request interrupted by user]"

// AppendInterrupted records that the user interrupted the current run. It is
// not a user message, so TotalUserMessages (and snapshot numbering) is kept.
func (s *Session) AppendInterrupted() {
	s.Messages = append(s.Messages, Message{Role: "user", Kind: KindInterrupt, Content: InterruptedNotice})
}

// AppendNote tells the model something the harness did, such as /revert
// putting files back. Like the interrupt marker it is not a user message.
func (s *Session) AppendNote(content string) {
	s.Messages = append(s.Messages, Message{Role: "user", Kind: KindNote, Content: content})
}

// RecordPromptTokens stores the provider's measured prompt size and the
// history size it was measured on. Zero keeps the last known values.
func (s *Session) RecordPromptTokens(n int) {
	if n > 0 {
		s.LastPromptTokens = n
		s.lastPromptChars = s.promptChars()
	}
}

// Len is the number of stored messages.
func (s *Session) Len() int {
	return len(s.Messages)
}

// Resumeable reports whether this session can continue on the given loop.

func (s *Session) Resumeable(kind Kind) error {
	return nil
}

// ReconcileKind restores the invariant sess.Kind == KindFor(sess.Provider, nativeToolCalling) when a saved session holds a decoupled kind/provider pair
// for example kind=ollama-native with provider=Openrouter.
func (s *Session) ReconcileKind() {
	nativeToolCalling := s.Kind != Envelope
	s.ToolCall = nativeToolCalling
	expected := KindFor(s.Provider, nativeToolCalling)

	if s.Kind == expected {
		return
	}

	s.Kind = expected
	s.SystemCache = newSystemCache(s.MaxTurns, s.ToolCall)
	s.SystemPrompt = s.SystemCache.compose()
}

// NewUID is timestamp-prefixed so a plain directory listing sorts by age, and
// random-suffixed so two sessions started in the same second never collide.
func NewUID() string {
	suffix := make([]byte, 4)
	if _, err := rand.Read(suffix); err != nil {
		return time.Now().UTC().Format("20060102T150405Z")
	}

	return time.Now().UTC().Format("20060102T150405Z") + "-" + hex.EncodeToString(suffix)
}
