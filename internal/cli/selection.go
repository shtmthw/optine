package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/shtmthw/optine/internal/dataTypes"
	"github.com/shtmthw/optine/internal/harnessCore"
	"github.com/shtmthw/optine/internal/harnessPermissions"
	"github.com/shtmthw/optine/internal/harnessSandbox"
	"github.com/shtmthw/optine/internal/harnessSession"
	"github.com/shtmthw/optine/internal/provider"
	"github.com/shtmthw/optine/internal/tui"
)

// providers are the local model servers /local can start on.
var providers = []option{
	{value: "Ollama", label: "Ollama   localhost:11434"},
	{value: "vLLM", label: "vLLM     localhost:8000"},
}

// connections are the services /connect can store an API key for.
var connections = []option{
	{value: "Openrouter", label: "OpenRouter   hosted models for /remote"},
	{value: "Tavily", label: "Tavily       hosted search backend for web_search"},
	{value: "OpenAI", label: "OpenAI       GPT models for /remote"},
	{value: "Anthropic", label: "Anthropic    Claude models for /remote"},
}

// pickSession opens the session picker. It is a variable so tests can drive
// /resume without a live TUI.
var pickSession = tui.PickSession

// notifyModelChanged updates the active TUI's provider/model line. It is a
// variable so tests can observe the call without a live TUI.
var notifyModelChanged = tui.NotifyModelChanged

func selectOption(reader *bufio.Reader, maxRange int, dataSlice []string) (string, error) {
	for range maxRange {

		input, err := reader.ReadString('\n')
		if err != nil {
			return "", err
		}

		input = strings.TrimSpace(input)

		n, err := strconv.Atoi(input)
		if err != nil || n < 1 || n > len(dataSlice) {
			fmt.Fprintf(os.Stderr, "enter a number from 1 to %d: ", len(dataSlice))
			continue
		}
		return dataSlice[n-1], nil
	}
	return "", fmt.Errorf("too many invalid attempts")
}

// selectProvider runs /local: pick a local server, pick a model, probe it,
// and start a session on it.
func selectProvider(reader *bufio.Reader) error {
	selectedProvider, err := chooseOption(reader, "Local provider", providers)
	if err != nil {
		return err
	}

	switch selectedProvider {
	case "Ollama":
		modelSlice, err := provider.OllamaGetModelData(context.Background())
		if err != nil {
			return fmt.Errorf("cannot reach Ollama on localhost:11434 (is `ollama serve` running?): %w", err)
		}

		if len(modelSlice) == 0 {
			return errors.New("Ollama has no models yet; pull one with `ollama pull <model>` and try again")
		}

		// A shared model is the only one there is, so there is nothing to ask.
		selectedModel := modelSlice[0]
		if os.Getenv(sharedModelEnv) == "" || len(modelSlice) > 1 {
			if selectedModel, err = selectModel(modelSlice, reader); err != nil {
				return err
			}
		}

		modelMetaData, err := provider.OllamaGetModelMetaData(context.Background(), selectedModel)
		if err != nil {
			return fmt.Errorf("reading %s's capabilities from Ollama: %w", selectedModel, err)
		}

		hasTools := slices.Contains(modelMetaData.Capabilities, "tools")
		reportToolSupport(selectedModel, hasTools)

		var ctxLimit int
		if err := withSpinner(fmt.Sprintf("Loading %s into Ollama", selectedModel), func() error {
			cl, err := provider.OllamaContextLength(context.Background(), selectedModel)
			if err != nil {
				return err
			}
			ctxLimit = cl
			return nil
		}); err != nil {
			return fmt.Errorf("loading model %q in Ollama: %w", selectedModel, err)
		}

		launcherOut.ok("%s loaded (%d token context)", selectedModel, ctxLimit)
		return runSession("Ollama", selectedModel, hasTools, ctxLimit, "", false, true)

	case "vLLM":
		return startVLLM(true)
	}

	return nil
}

// startVLLM starts a session on the model the server on localhost:8000 has
// loaded.
func startVLLM(localOnly bool) error {
	modelName, err := provider.VLLMGetModelData(context.Background())
	if err != nil {
		return fmt.Errorf("cannot reach vLLM on localhost:8000 (is the server running?): %w", err)
	}

	var nativeToolCall bool
	if err := withSpinner(fmt.Sprintf("Checking %s for tool calling", modelName), func() error {
		ok, err := provider.VLLMRunSmokeTest(context.Background(), modelName)
		nativeToolCall = ok
		return err
	}); err != nil {
		return fmt.Errorf("vLLM tool-calling check for %s: %w", modelName, err)
	}

	reportToolSupport(modelName, nativeToolCall)

	contextLimit, err := provider.VLLMGetModelContextLength(context.Background())
	if err != nil {
		launcherOut.warn("could not read the vLLM context window (%v); using the default", err)
	}

	return runSession("vLLM", modelName, nativeToolCall, contextLimit, "", false, localOnly)
}

// reportToolSupport tells the user which tool protocol the session will use.
func reportToolSupport(model string, native bool) {
	if native {
		launcherOut.ok("%s supports native tool calling", model)
		return
	}

	launcherOut.warn("%s has no native tool calling; optine will drive tools through its JSON envelope protocol", model)
}

// runAgentSession owns the session for the whole TUI lifetime.
func RunAgentSession(providerName string, modelName string, nativeToolCalling bool, contextLimit int, sessionUidfromCli string, fromCLI bool, localOnly bool) error {
	// Tools run against the process working directory, so that is the
	// session's Directory.
	CWD, wdErr := os.Getwd()
	if wdErr != nil {
		log.Printf("working directory unavailable: %v", wdErr)
		CWD = "unknown"
	}

	agentConf := dataTypes.AgentConfig{
		Provider:          providerName,
		Model:             modelName,
		NativeToolCalling: nativeToolCalling,
	}

	sess, err := sessionForRun(harnessSession.Config{
		Provider:     providerName,
		Model:        modelName,
		Directory:    CWD,
		Kind:         harnessSession.KindFor(providerName, nativeToolCalling),
		ContextLimit: contextLimit,
		MaxTurns:     harnessCore.MaxTurns,
		LocalOnly:    localOnly,
		ToolCall:     nativeToolCalling,
	}, sessionUidfromCli)
	if err != nil {
		return err
	}

	// A compaction that no longer matches the history would send the model
	// half a conversation, so such a session is refused.
	if err := sess.ValidateCompaction(); err != nil {
		return err
	}

	// A session in Secure Mode never runs without its sandbox.
	if err := activateSecure(sess); err != nil {
		return fmt.Errorf("session %s is in Secure Mode, which cannot start here, so it was not opened: %w", sess.UID, err)
	}
	defer func() {
		harnessSandbox.Deactivate()
		setSecure(-1)
		clearDecisions()
	}()

	var initialMessages []tui.Message
	if strings.TrimSpace(sessionUidfromCli) != "" {
		initialMessages = tui.TranscriptMessages(sess.Transcript())
	}

	launcherOut.info("session %s · %s · %s · %s", sess.UID, providerName, modelName, sess.Directory)

	// What the model accepts for /effort; vLLM needs a short probe request.
	var effortNotice string
	_ = withSpinner(fmt.Sprintf("Checking %s for effort levels", sess.Model), func() error {
		effortNotice = refreshEffortSupport(context.Background(), sess)
		return nil
	})
	if effortNotice != "" {
		launcherOut.warn("%s", effortNotice)
	}

	configDir := filepath.Dir(harnessPermissions.AuthPath)

	JustCompacted := false

	agent := func(ctx context.Context, modelProvider string, modelName string, msg string, r *bufio.Reader) (tui.AgentResult, error) {
		msg = strings.TrimSpace(msg)
		promptReader = r

		if msg == "/model" {
			modelProviders := make(map[string]string)
			modelToolSupport := make(map[string]bool)
			// Only holds limits that are cheap to get (hosted models, vLLM).
			// Ollama limits are resolved lazily after selection.
			modelContextLimits := make(map[string]int)

			ollamaModelNames, err := provider.OllamaGetModelData(ctx)
			if err == nil {
				for _, model := range ollamaModelNames {
					hasTools := false
					meta, metaErr := provider.OllamaGetModelMetaData(ctx, model)
					if metaErr == nil {
						hasTools = slices.Contains(meta.Capabilities, "tools")
					}

					modelProviders[model] = "Ollama"
					modelToolSupport[model] = hasTools
				}
			}

			if !sess.LocalOnly {
				loadOpenRouterCatalog()
				for _, name := range provider.HostedProviders {
					if !hasKey(name) {
						continue
					}
					models, err := provider.HostedModels(ctx, name)
					if err != nil {
						log.Printf("%s models: %v", name, err)
						continue
					}
					for _, model := range models {
						modelProviders[model.ID] = name
						modelToolSupport[model.ID] = true
						modelContextLimits[model.ID] = model.ContextLength
					}
				}
				for _, model := range provider.AllOpenrouterModels {
					modelProviders[model.ID] = "Openrouter"
					modelToolSupport[model.ID] = slices.Contains(model.SupportedParameters, "tools")
					modelContextLimits[model.ID] = model.ContextLength
				}
			}

			modelName, vllmErr := provider.VLLMGetModelData(ctx)
			if vllmErr == nil && modelName != "" {
				hasTools, smokeErr := provider.VLLMRunSmokeTest(ctx, modelName)
				if smokeErr != nil {
					log.Printf("vLLM smoke test failed: %v", smokeErr)
					hasTools = false
				}
				ctxLimit, ctxErr := provider.VLLMGetModelContextLength(ctx)
				if ctxErr != nil || ctxLimit <= 0 {
					log.Printf("vLLM context window probe failed: %v", ctxErr)
					ctxLimit = harnessSession.DefaultContextLimit
				}
				modelProviders[modelName] = "vLLM"
				modelToolSupport[modelName] = hasTools
				modelContextLimits[modelName] = ctxLimit
			}

			ids := make([]string, 0, len(modelProviders))
			for id := range modelProviders {
				ids = append(ids, id)
			}
			sort.Strings(ids)

			selected, _ := tui.PickModel(ids)

			if selected != "" {
				sess.Provider = modelProviders[selected]
				sess.Model = selected
				sess.Kind = harnessSession.KindFor(sess.Provider, modelToolSupport[selected])

				var ctxLimit int
				if sess.Provider == "Ollama" {
					// Loads the model into memory, so run it for the selected model only.
					tui.NotifyModelLoading(true, selected)
					cl, clErr := provider.OllamaContextLength(ctx, selected)
					tui.NotifyModelLoading(false, "")
					if clErr != nil {
						log.Printf("ollama context length for %q: %v", selected, clErr)
					} else {
						ctxLimit = cl
					}
				} else {
					ctxLimit = modelContextLimits[selected]
				}
				if ctxLimit <= 0 {
					ctxLimit = harnessSession.DefaultContextLimit
				}

				sess.ContextLimit = ctxLimit
				nextNativeToolSupport := modelToolSupport[selected]

				if sess.ToolCall != nextNativeToolSupport {
					if err := harnessSession.ReplaceSessionSysPrompt(nextNativeToolSupport, sess); err != nil {
						log.Printf("error occurred while replacing the session system prompt: %v", err)
					}
				}

				agentConf.Provider = sess.Provider
				agentConf.Model = sess.Model
				agentConf.NativeToolCalling = modelToolSupport[selected]

				tui.NotifyModelChanged(agentConf.Provider, agentConf.Model, sess.UID)

				// The level stays; it is sent only if the new model takes it.
				if notice := refreshEffortSupport(ctx, sess); notice != "" {
					log.Println(notice)
				}
			}

			return tui.AgentResult{}, nil
		}
		if msg == "/new" {

			if sess.TotalUserMessages <= 0 {
				log.Println("Already in a new session.")
				return tui.AgentResult{}, nil
			}
			// Start from what config was being used for the very last model
			newSess, err := sessionForRun(harnessSession.Config{
				Provider:     agentConf.Provider,
				Model:        agentConf.Model,
				Directory:    CWD,
				Kind:         harnessSession.KindFor(agentConf.Provider, agentConf.NativeToolCalling),
				ContextLimit: sess.ContextLimit,
				MaxTurns:     harnessCore.MaxTurns,
				LocalOnly:    sess.LocalOnly,
				ToolCall:     agentConf.NativeToolCalling,
				Effort:       sess.Effort,
			}, "")
			if err != nil {
				log.Printf("error occurred while shifting to a new session: %v", err)
				return tui.AgentResult{}, nil
			}
			// Same model, so the same support.
			newSess.EffortSupport = sess.EffortSupport

			// Secure Mode stays on: /new is no way to turn it off.
			if sess.Secure {
				newSess.Secure, newSess.SecureFrom = true, 1
				if err := activateSecure(newSess); err != nil {
					log.Printf("no new session: its Secure Mode sandbox cannot start: %v", err)
					return tui.AgentResult{}, nil
				}
			}
			clearDecisions()
			sess = newSess
			JustCompacted = false
			notifyModelChanged(sess.Provider, sess.Model, sess.UID)

			return tui.AgentResult{
				Messages: tui.TranscriptMessages(sess.Transcript()),
			}, nil

		}

		if msg == "/resume" || strings.HasPrefix(msg, "/resume ") {
			next, lines := resumeSession(sess.LocalOnly)
			for _, line := range lines {
				log.Println(line)
			}

			if next == nil {
				return tui.AgentResult{}, nil
			}

			// Check before switching, so a session that cannot be opened leaves the current one fully in place.
			if err := next.ValidateCompaction(); err != nil {
				log.Printf("cannot resume session %s: %v", next.UID, err)
				// resumeSession already pointed the header at next; point it back.
				if harnessSession.OnActiveSession != nil {
					harnessSession.OnActiveSession(sess.UID)
				}
				notifyModelChanged(sess.Provider, sess.Model, sess.UID)
				return tui.AgentResult{}, nil
			}

			// Secure Mode stays on: a Casual session opened from a Secure one
			// is switched to Secure Mode too. A Secure one never opens without
			// its sandbox.
			if sess.Secure && !next.Secure {
				next.Secure, next.SecureFrom = true, next.TotalUserMessages+1
			}
			if err := activateSecure(next); err != nil {
				log.Printf("cannot resume session %s: its Secure Mode sandbox cannot start: %v", next.UID, err)
				if harnessSession.OnActiveSession != nil {
					harnessSession.OnActiveSession(sess.UID)
				}
				notifyModelChanged(sess.Provider, sess.Model, sess.UID)
				return tui.AgentResult{}, nil
			}
			clearDecisions()
			notifyCommands(sessionCommands(next))

			sess = next
			JustCompacted = false

			agentConf.Provider = sess.Provider
			agentConf.Model = sess.Model
			agentConf.NativeToolCalling = sess.ToolCall

			// The resumed session brings its own level and maybe another model.
			if notice := refreshEffortSupport(ctx, sess); notice != "" {
				log.Println(notice)
			}

			// Replace the pane with the newly-loaded conversation.
			return tui.AgentResult{
				Messages: tui.TranscriptMessages(next.Transcript()),
			}, nil
		}

		// re-does the /revert'ed changes
		// Only the latest message's files are reverted or redone; multi-message
		// reversion and transcript undo are not handled here.
		if msg == "/revert" || msg == "/redo" {
			if sess.Secure {
				secureRestore(sess, r, msg == "/redo")
			} else {
				restoreLatestRun(sess, configDir, msg == "/redo")
			}
			return tui.AgentResult{}, nil
		}

		switch msg {
		case "/sandb":
			runSandb(sess)
			return tui.AgentResult{}, nil
		case "/review":
			runReview(ctx, sess, r)
			return tui.AgentResult{}, nil
		case "/merge":
			runMerge(ctx, sess, r)
			return tui.AgentResult{}, nil
		case "/discard":
			runDiscard(sess, r)
			return tui.AgentResult{}, nil
		case "/network":
			runNetwork(sess)
			return tui.AgentResult{}, nil
		}

		// Picking a message rewinds everything at once (see rewind.go).
		if msg == "/rewind" {
			result := openRewind(sess, configDir)
			if result.Messages != nil {
				JustCompacted = false // what the rewind left has not just been compacted
			}
			return result, nil
		}

		if msg == "/effort" || strings.HasPrefix(msg, "/effort ") {
			for _, line := range runEffort(sess, strings.TrimPrefix(msg, "/effort")) {
				log.Println(line)
			}
			return tui.AgentResult{}, nil
		}
		if msg == "/compact" {
			if sess.TotalUserMessages <= 0 || JustCompacted {
				log.Println("Can not compact a session with no messages or if just compacted.")
				return tui.AgentResult{}, nil

			}
			err := compactSession(sess, agentConf.Provider, agentConf.Model, ctx, &JustCompacted)
			if err != nil {
				return logErrResult(err)
			}
			log.Println("Session Compacted.")
			return tui.AgentResult{}, nil

		}

		if strings.HasPrefix(msg, "/") {
			RunCommand(msg, true, r)
			return tui.AgentResult{}, nil
		}

		ans, err := sess.NearlyFull()
		if err != nil {
			return logErrResult(err)
		}
		if ans {
			if err := compactSession(sess, agentConf.Provider, agentConf.Model, ctx, &JustCompacted); err != nil {
				logAutoCompactionError(err)
			}
		}

		// The loop calls this before any request that would fill most of the
		// window, for as long as it keeps compacting.
		midRunCompacted := false
		compactMidRun := func() bool {
			if err := compactSession(sess, agentConf.Provider, agentConf.Model, ctx, &JustCompacted); err != nil {
				logAutoCompactionError(err)
				return false
			}
			log.Println("Session Compacted.")
			midRunCompacted = true
			return true
		}

		answer, err := harnessCore.AgentLoop(ctx, sess, agentConf, msg, r, compactMidRun)
		if sb := harnessSandbox.Active(); sess.Secure && sb != nil {
			setSecure(sb.Count())
		}

		JustCompacted = midRunCompacted
		return tui.AgentResult{Response: answer}, err
	}

	if err := tui.Run(agentConf.Provider, agentConf.Model, CWD, sess.UID, headerEffort(sess), initialMessages, sessionCommands(sess), agent); err != nil {
		if errors.Is(err, tui.ErrQuit) {
			return err
		}
		return fmt.Errorf("agent interface: %w", err)
	}

	// A session is written on its first message; an empty one leaves nothing
	// to resume.
	if sess.RunCount > 0 {
		launcherOut.info("left session %s.", sess.UID)
	}

	return nil
}

// resumeSession lists the saved sessions, lets the user pick one, and loads
// it. It returns the loaded session and any status lines to log; a nil session
// means the user cancelled or there was nothing to resume.
func resumeSession(localAgent bool) (*harnessSession.Session, []string) {
	metas, err := harnessSession.List("", false)
	if err != nil {
		return nil, []string{"cannot read saved sessions: " + err.Error()}
	}

	eligible := make([]harnessSession.Meta, 0, len(metas))

	switch localAgent {
	case false:
		for _, meta := range metas {
			if meta.LocalOnly {
				continue
			}

			eligible = append(eligible, meta)
		}
	case true:
		for _, meta := range metas {
			if !meta.LocalOnly {
				continue
			}

			eligible = append(eligible, meta)
		}
	}

	if len(eligible) == 0 {
		return nil, []string{"no saved sessions for this provider and directory"}
	}

	selected, ok := pickSession(eligible)
	if !ok || selected == "" {
		return nil, nil
	}

	next, err := harnessSession.Load(selected)
	if err != nil {
		return nil, []string{"cannot load session " + selected + ": " + err.Error()}
	}

	if harnessSession.OnActiveSession != nil {
		harnessSession.OnActiveSession(next.UID)
	}

	notifyModelChanged(next.Provider, next.Model, next.UID)

	return next, nil
}

func selectModel(modelSlice []string, reader *bufio.Reader) (string, error) {
	return chooseOption(reader, "Model", plainOptions(modelSlice))
}

// logErrResult logs err and returns the empty result that ends the turn
// without stopping the TUI. Use it as: return logErrResult(err).
func logErrResult(err error) (tui.AgentResult, error) {
	log.Println(err)
	return tui.AgentResult{}, nil
}

// compactSession runs one compaction and saves it. Every compaction
// (/compact, auto, mid-run) goes through here. A compaction that could not
// be saved still counts; the next save writes it.
func compactSession(sess *harnessSession.Session, provider, model string, ctx context.Context, JustCompacted *bool) error {
	tui.NotifyCompacting(true)
	defer tui.NotifyCompacting(false)

	if err := CompactSession(sess, provider, model, ctx); err != nil {
		return err
	}

	*JustCompacted = true
	// Scale the measured size down to the compacted history.
	sess.RescalePromptTokens()

	if err := harnessSession.Commit(sess); err != nil {
		log.Printf("Session compacted, but it could not be saved: %v", err)
	}

	return nil
}

// logAutoCompactionError reports an automatic compaction that did not happen.
// A refusal is normal (nothing older is left), so it is not reported.
func logAutoCompactionError(err error) {
	switch {
	case errors.Is(err, ErrNothingToCompact):
	case errors.Is(err, context.Canceled):
		log.Println("Compaction cancelled.")
	default:
		log.Printf("Compaction failed: %v", err)
	}
}
