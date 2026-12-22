package harnessCore

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"

	"github.com/shtmthw/optine/internal/harnessPermissions"
	"github.com/shtmthw/optine/internal/harnessSession"
	"github.com/shtmthw/optine/internal/provider"
)

// hostedStop says why a hosted model's reply ended.
type hostedStop int

const (
	stopDone      hostedStop = iota // it finished, or it wants tools run
	stopCutOff                      // it reached the output limit
	stopWindowEnd                   // it reached the end of the context window
)

// hostedReply is one reply in the session's form.
type hostedReply struct {
	message      harnessSession.Message
	promptTokens int
	stop         hostedStop
}

// hostedRequest is one request, built from the session.
type hostedRequest struct {
	key      string
	model    provider.HostedModel
	system   string
	messages []harnessSession.Message
	effort   harnessSession.Effort // default when the model does not take it
	tools    bool
}

// hostedChat sends one request to a hosted provider's own API.
type hostedChat func(ctx context.Context, req hostedRequest) (hostedReply, error)

var hostedChats = map[string]hostedChat{
	"OpenAI":    openAIResponsesChat,
	"Anthropic": anthropicChat,
}

var (
	// ErrOutputLimit means the reply was all reasoning when it was cut off.
	ErrOutputLimit = errors.New("the model reached its output limit before it answered; try again with a lower /effort or a smaller request")
	// ErrRefused means the provider's safety checks stopped the reply.
	ErrRefused = errors.New("the provider's safety checks stopped this reply")
	// ErrRejectedKey means the saved API key does not work.
	ErrRejectedKey = errors.New("the provider rejected the saved API key; save a working one with /connect")
)

// badToolArguments wraps ErrMalformedJSON for a reply whose tool call was not
// valid JSON, so the correction can say so.
type badToolArguments struct{ error }

func (e badToolArguments) Unwrap() []error { return []error{ErrMalformedJSON, e.error} }

const cutOffToolCallNotice = "Your last reply reached the output limit before its tool call was complete, so nothing was run. Do the same work in smaller tool calls, for example by writing a long file in parts."

// newHostedRequest looks up the key and the model for one run.
func newHostedRequest(ctx context.Context, providerName, modelName string) (hostedChat, hostedRequest, error) {
	chat, ok := hostedChats[providerName]
	if !ok {
		return nil, hostedRequest{}, fmt.Errorf("unsupported provider %q", providerName)
	}
	key, err := harnessPermissions.GetAPIKey(providerName)
	if err != nil {
		return nil, hostedRequest{}, err
	}
	model, err := provider.HostedModelInfo(ctx, providerName, modelName)
	if err != nil {
		return nil, hostedRequest{}, err
	}

	return chat, hostedRequest{key: key, model: model}, nil
}

// hostedToolLoop is the tool loop for OpenAI and Anthropic.
func hostedToolLoop(ctx context.Context, reader *bufio.Reader, providerName, modelName string, sess *harnessSession.Session, compact CompactFunc) (string, error) {
	chat, req, err := newHostedRequest(ctx, providerName, modelName)
	if err != nil {
		return "", err
	}
	req.tools = true
	if sess.EffortSupport.Accepts(sess.Effort) {
		req.effort = sess.Effort
	}

	turns := baseTurns
	badBodies := 0
	fit := newContextFitter(sess, compact)
	for turn := 0; turn < turns; turn++ {
		if err := fit.beforeRequest(); err != nil {
			return "", err
		}

		req.system, req.messages = sess.ModelSystemPrompt(), sess.ModelMessages()
		reply, err := chat(ctx, req)
		sess.RecordPromptTokens(reply.promptTokens)

		if err == nil {
			err = unusableReply(reply)
		}
		if err != nil {
			if errors.Is(err, ErrMalformedJSON) {
				correction, abort := handleMalformedBody(&badBodies, err)
				if abort != nil {
					return "", abort
				}
				var bad badToolArguments
				if errors.As(err, &bad) {
					correction = bad.Error()
				}
				turns = extendTurns(turns)
				log.Printf("%s turn %d: unusable reply (%d/%d), asking model to re-issue", providerName, turn+1, badBodies, maxBadBodies)
				sess.Messages = append(sess.Messages, harnessSession.RetryNotice(correction))
				continue
			}
			if retry, end := fit.tooLong(err); retry {
				turns = extendTurns(turns)
				log.Printf("%s turn %d: the request was too long for the context window; sending it again shrunk", providerName, turn+1)
				continue
			} else if end != nil {
				return "", end
			}
			return "", err
		}
		badBodies = 0

		if len(reply.message.ToolCalls) == 0 {
			if reply.stop != stopDone {
				log.Printf("%s: the reply was cut off at the model's output limit", modelName)
			}
			// Persist the final answer too.
			sess.Messages = append(sess.Messages, reply.message)
			return reply.message.Content, nil
		}

		harnessSession.NotifyAssistant(reply.message.Content)
		runToolBlock(ctx, reader, sess, reply.message)
		turns = extendTurns(turns)
	}

	return "", ErrMaxInferenceCalls
}

// unusableReply is the error for a reply that can be neither run nor shown.
// A tool call in a reply that was cut off may be incomplete, so it never runs.
func unusableReply(reply hostedReply) error {
	calls, empty := len(reply.message.ToolCalls) > 0, strings.TrimSpace(reply.message.Content) == ""

	switch {
	case reply.stop == stopWindowEnd && (calls || empty):
		return fmt.Errorf("%w: the reply did not fit", ErrContextLength)
	case reply.stop == stopCutOff && calls:
		return badToolArguments{errors.New(cutOffToolCallNotice)}
	case reply.stop == stopCutOff && empty:
		return ErrOutputLimit
	case !calls && empty:
		return ErrEmptyFinalAnswer
	}

	return nil
}

// summarizeHosted sends compaction's one request, with no tools.
func summarizeHosted(ctx context.Context, providerName, modelName, systemPrompt, prompt string) (string, error) {
	chat, req, err := newHostedRequest(ctx, providerName, modelName)
	if err != nil {
		return "", err
	}
	req.system = systemPrompt
	req.messages = []harnessSession.Message{{Role: "user", Content: prompt}}

	reply, err := chat(ctx, req)
	if err != nil {
		return "", err
	}
	if reply.stop != stopDone {
		return "", ErrSummaryCutOff
	}

	return reply.message.Content, nil
}

// rawReply returns the reply's parts as providerName sent them, or false for
// a message from another provider, which has to be rebuilt.
func rawReply(msg harnessSession.Message, providerName string) ([]json.RawMessage, bool) {
	if msg.Provider != providerName || len(msg.Raw) == 0 {
		return nil, false
	}

	var parts []json.RawMessage
	if err := json.Unmarshal(msg.Raw, &parts); err != nil || len(parts) == 0 {
		return nil, false
	}

	return parts, true
}

// callIDs pairs tool results with their calls by position, the way
// runToolBlock stores them. IDs from another provider can be missing,
// repeated, or hold characters this one refuses, so calls that are rebuilt
// get new ones. They depend only on the message's place in the history, so a
// call keeps its ID from one request to the next.
type callIDs struct{ pending []string }

func (c *callIDs) call(index, i int, original string, raw bool) string {
	id := original
	if !raw {
		id = fmt.Sprintf("call_%d_%d", index, i)
	}
	c.pending = append(c.pending, id)

	return id
}

func (c *callIDs) result(original string) string {
	if len(c.pending) == 0 {
		return original
	}
	id := c.pending[0]
	c.pending = c.pending[1:]

	return id
}
