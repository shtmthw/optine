package harnessTools

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/shtmthw/optine/internal/approval"
	"github.com/shtmthw/optine/internal/harnessPermissions"
	"github.com/shtmthw/optine/internal/harnessProxy"
	"github.com/shtmthw/optine/internal/harnessSandbox"
	"github.com/shtmthw/optine/internal/platform"
)

var (
	BashMu      sync.Mutex // one bash call at a time, grants and the audit log stay consistent
	SessionOnce sync.Once
	TheSession  *harnessPermissions.BashSession
	SessionErr  error
)

// BashToolCall runs one bash tool call. The workspace root is resolved once
// from the starting directory; the model cannot change it.
func BashToolCall(ctx context.Context, raw json.RawMessage, reader *bufio.Reader) harnessPermissions.BashOutcome {
	BashMu.Lock()
	defer BashMu.Unlock()

	SessionOnce.Do(func() {
		if _, _, err := platform.BashCommand(""); err != nil {
			SessionErr = err
			return
		}
		auditPath, err := harnessPermissions.DefaultAuditPath()
		if err != nil {
			SessionErr = err
			return
		}
		TheSession, SessionErr = harnessPermissions.NewBashSession("", auditPath)
		if SessionErr == nil {
			harnessProxy.SetWorkspace(TheSession.Root)
		}
	})
	if SessionErr != nil {
		return harnessPermissions.BashOutcome{Text: "bash is unavailable: " + SessionErr.Error()}
	}
	return bashTool(ctx, TheSession, raw, reader)
}

func bashTool(ctx context.Context, s *harnessPermissions.BashSession, raw json.RawMessage, reader *bufio.Reader) harnessPermissions.BashOutcome {
	args, err := decodeBashArgs(raw)
	if err != nil {
		return harnessPermissions.BashOutcome{Text: fmt.Sprintf(
			`invalid arguments: %v. expected {"command": string, "description": string (optional), "timeout_ms": int (optional)}`, err)}
	}

	// In Secure Mode the policy sees what the sandbox sees: the staged
	// changes over the workspace. A sandbox for another workspace never runs.
	sb := harnessSandbox.Active()
	fsys := harnessPermissions.HostFS
	if sb != nil {
		if sb.Root != s.Root {
			return harnessPermissions.BashOutcome{Text: fmt.Sprintf("not run: the Secure Mode sandbox is for %s, not %s", sb.Root, s.Root)}
		}
		fsys = sb.FS()
	}

	// Classify; an error means the command cannot be analyzed and is denied.
	actions, err := harnessPermissions.ClassifyCommandIn(fsys, args.Command, s.Root)
	if err != nil {
		harnessPermissions.WriteAudit(s.AuditPath, harnessPermissions.AuditRecord{Command: args.Command, Dir: s.Root, Decision: "deny", By: "policy", Reason: err.Error()})
		return harnessPermissions.BashOutcome{
			Text: "denied: " + err.Error() + ". Rewrite it as simple commands (no $(...), variables, loops, subshells, heredocs).",
		}
	}

	decision, why := harnessPermissions.BashPolicy(actions, s.Root, s.Grants)
	by := "rule"
	switch decision {
	case harnessPermissions.Deny:
		harnessPermissions.WriteAudit(s.AuditPath, harnessPermissions.AuditRecord{Command: args.Command, Dir: s.Root, Actions: actions, Decision: "deny", By: "policy", Reason: why})
		return harnessPermissions.BashOutcome{Text: "denied: " + why}

	case harnessPermissions.Ask:
		by = "user"
		ans, err := harnessPermissions.AskFunc("bash", reader, harnessPermissions.BashArgsMap(args), harnessPermissions.AskContent(actions, why))
		if err != nil { // closed stdin, read error...: fail closed
			harnessPermissions.WriteAudit(s.AuditPath, harnessPermissions.AuditRecord{Command: args.Command, Dir: s.Root, Actions: actions, Decision: "deny", By: "user", Reason: "approval prompt failed: " + err.Error()})
			return harnessPermissions.BashOutcome{Text: "not run: the approval prompt failed: " + err.Error()}
		}
		switch ans {
		case harnessPermissions.Once:
		case harnessPermissions.Remember:
			// Remember grants these exact commands, not the whole bash tool.
			for _, a := range actions {
				if d, _ := harnessPermissions.PolicyForAction(a, s.Root); d == harnessPermissions.Ask && len(a.Argv) > 0 {
					s.Grants = append(s.Grants, harnessPermissions.Grant{Argv: strings.Join(a.Argv, "\x00"), Dir: a.Dir})
				}
			}
		default:
			harnessPermissions.WriteAudit(s.AuditPath, harnessPermissions.AuditRecord{Command: args.Command, Dir: s.Root, Actions: actions, Decision: "deny", By: "user", Reason: why})
			return harnessPermissions.BashOutcome{Text: "the user denied this command: " + why}
		}
	}

	// An interrupt can land while the approval prompt is up; never start a
	// command after the user has asked the run to stop.
	if ctx.Err() != nil {
		harnessPermissions.WriteAudit(s.AuditPath, harnessPermissions.AuditRecord{Command: args.Command, Dir: s.Root, Actions: actions, Decision: "deny", By: "user", Reason: "interrupted by user"})
		return harnessPermissions.BashOutcome{Text: "not run: interrupted by user"}
	}

	// Log before running; if the audit write fails, do not run.
	rec := harnessPermissions.AuditRecord{Command: args.Command, Dir: s.Root, Actions: actions, Decision: "allow", By: by, Reason: why}
	if err := harnessPermissions.WriteAudit(s.AuditPath, rec); err != nil {
		return harnessPermissions.BashOutcome{Text: "not run: audit log unavailable: " + err.Error()}
	}

	// Run exactly the string that was classified.
	timeout := harnessPermissions.DefaultTimeout
	if args.TimeoutMs > 0 {
		timeout = min(time.Duration(args.TimeoutMs)*time.Millisecond, harnessPermissions.MaxTimeout)
	}
	text, code := execBash(ctx, sb, s.Root, args.Command, timeout, reader)

	harnessPermissions.WriteAudit(s.AuditPath, harnessPermissions.AuditRecord{Command: args.Command, Dir: s.Root, Decision: "exit_after_execution", ExitCode: &code})
	return harnessPermissions.BashOutcome{Text: text}
}

// execBash runs command through the network proxy: in the sandbox when sb is
// set (the proxy is then its only way out), otherwise directly with the proxy
// variables set, which tools may ignore. Unknown hosts are asked about while
// the command runs.
func execBash(ctx context.Context, sb *harnessSandbox.Sandbox, root, command string, timeout time.Duration, reader *bufio.Reader) (string, int) {
	release := harnessProxy.Attend(func(hostport string, secure bool) harnessProxy.Answer {
		return askNetwork(reader, hostport, secure)
	})
	defer release()

	if sb != nil {
		return sb.Exec(ctx, command, timeout)
	}

	env := harnessPermissions.CleanEnv()
	note := ""
	if proxyURL, err := harnessProxy.CasualURL(); err == nil {
		env = append(env, harnessProxy.Env(proxyURL)...)
	} else {
		note = "\n[network proxy unavailable, ran without it: " + err.Error() + "]"
	}

	text, code := harnessPermissions.ExecBashEnv(ctx, command, root, env, timeout)
	return text + note, code
}

// secureNetworkChoices are the buttons of a Secure Mode network prompt.
// Casual Mode keeps the usual once / always (this session) / no prompt.
var secureNetworkChoices = []approval.Choice{
	{Key: "y", Label: "[y] once"},
	{Key: "s", Label: "[s] session"},
	{Key: "a", Label: "[a] always"},
	{Key: "n", Label: "[N] no"},
}

// askNetwork asks whether bash may reach hostport. A failed prompt is a no.
func askNetwork(reader *bufio.Reader, hostport string, secure bool) harnessProxy.Answer {
	args := map[string]any{"connect": hostport}

	if !secure {
		ans, err := harnessPermissions.AskFunc("network", reader, args,
			"bash wants to reach "+hostport+" through optine's proxy. In Casual Mode only tools that honour proxy settings come through here; /network can allow every domain for this session.")
		switch {
		case err != nil:
			return harnessProxy.Deny
		case ans == harnessPermissions.Once:
			return harnessProxy.Once
		case ans == harnessPermissions.Remember:
			return harnessProxy.Session
		}
		return harnessProxy.Deny
	}

	key, err := harnessPermissions.AskToolChoice("network", reader, args,
		"sandboxed bash wants to reach "+hostport+". In Secure Mode this proxy is its only way out. session = until optine exits, always = saved for this workspace.", secureNetworkChoices)
	if err != nil {
		return harnessProxy.Deny
	}
	switch key {
	case "y":
		return harnessProxy.Once
	case "s":
		return harnessProxy.Session
	case "a":
		return harnessProxy.Always
	}

	return harnessProxy.Deny
}

// decodeBashArgs parses the tool call arguments.
func decodeBashArgs(raw json.RawMessage) (harnessPermissions.BashArgs, error) {
	var a harnessPermissions.BashArgs
	// Some servers send arguments as a JSON string.
	if len(raw) > 0 && raw[0] == '"' {
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return a, err
		}
		raw = json.RawMessage(s)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields() // reject a model-supplied "workdir"
	if err := dec.Decode(&a); err != nil {
		return a, err
	}
	if strings.TrimSpace(a.Command) == "" {
		return a, errors.New("command is required")
	}
	if len(a.Command) > harnessPermissions.MaxCommandLen {
		return a, errors.New("command too long")
	}
	return a, nil
}
