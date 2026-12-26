package harnessPermissions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/shtmthw/optine/internal/platform"
)

const (
	MaxOutput      = 64 * 1024
	MaxCommandLen  = 8 * 1024
	DefaultTimeout = 30 * time.Second
	MaxTimeout     = 60 * time.Minute
)

type Decision int

const (
	Allow Decision = iota // ordered: the strictest decision across actions wins
	Ask
	Deny
)

// Grant is what Remember saves for bash: this exact argv in this exact dir.
type Grant struct {
	Argv string // argv joined with NUL
	Dir  string
}

type BashSession struct {
	Root      string // resolved workspace root, set once, never from the model
	Grants    []Grant
	AuditPath string // JSONL file
}

// BashArgs is what the model sends. There is deliberately no "workdir".
type BashArgs struct {
	Command     string `json:"command"`
	Description string `json:"description,omitempty"`
	TimeoutMs   int    `json:"timeout_ms,omitempty"`
}

// BashOutcome is what the agent loop gets back.
type BashOutcome struct {
	Text string // goes back to the model as the tool result
}

// DefaultAuditPath derives the audit file from AuthPath, the single resolved
// config path. An empty AuthPath means startup never resolved the dir.
func DefaultAuditPath() (string, error) {
	if AuthPath == "" {
		return "", fmt.Errorf("optine config dir unavailable, AuthPath was never resolved")
	}
	dir := filepath.Dir(AuthPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	return filepath.Join(dir, "audit.jsonl"), nil
}

// NewBashSession resolves the workspace root from rootArg, or from the current
// directory when rootArg is empty.
func NewBashSession(rootArg, auditPath string) (*BashSession, error) {
	if rootArg == "" {
		wd, err := os.Getwd()
		if err != nil {
			return nil, err
		}
		rootArg = wd
	}
	root, err := resolvePath(rootArg, ".")
	if err != nil {
		return nil, err
	}

	// ~ and the workspace are different things. If home is inside the root
	// (root is "/", "/home" or home itself) everything in home counts as inside.
	home, err := resolvePath(homeDir, ".")
	if err != nil {
		return nil, err
	}
	if insideRootFold(root, home) {
		return nil, fmt.Errorf("workspace root %q contains your home dir, pick a project directory", root)
	}
	return &BashSession{Root: root, AuditPath: auditPath}, nil
}

// bashPolicy returns the strictest decision over all actions.
func BashPolicy(actions []Action, root string, grants []Grant) (Decision, string) {
	worst, reason := Allow, ""
	for _, a := range actions {
		d, why := PolicyForAction(a, root)
		if d == Ask && HasGrant(grants, a) { // only Ask can be granted, never Deny
			d = Allow
		}
		if d > worst {
			worst, reason = d, why
		}
	}
	return worst, reason
}

func PolicyForAction(a Action, root string) (Decision, string) {
	// deny first, across every path
	for _, p := range a.Paths {
		if IsSensitive(p.Path) {
			return Deny, "touches a sensitive path: " + p.Path
		}
		if p.Mode&(Write|Delete) != 0 && IsProtected(p.Path) {
			return Deny, "writes optine's own state (network allowlist or sandbox staging): " + p.Path
		}
	}

	// The cwd tree stays trusted dynamically; approvedDirs adds directories
	// approved by "always" and the app config dir.
	if !InsideRoot(root, a.Dir) && !approvedDirs[a.Dir] {
		return Ask, "runs in " + a.Dir + ", outside approved directories"
	}
	for _, p := range a.Paths {
		if InsideRoot(root, p.Path) || approvedPath(p.Path) {
			continue
		}
		// Reading saved tool output needs no approval; writing to it does.
		if p.Mode == Read && InsideSavedToolOutput(p.Path) {
			continue
		}
		return Ask, "touches " + p.Path + ", outside approved directories"
	}
	if a.Class&Delete != 0 {
		return Ask, "deletes or overwrites files"
	}
	if a.Class&Network != 0 {
		return Ask, "uses the network"
	}
	if a.Class&Exec != 0 {
		return Ask, "runs a program whose effects can't be checked"
	}
	return Allow, ""
}

func HasGrant(grants []Grant, a Action) bool {
	if len(a.Argv) == 0 {
		return false
	}
	key := strings.Join(a.Argv, "\x00")
	for _, g := range grants {
		if g.Argv == key && g.Dir == a.Dir {
			return true
		}
	}
	return false
}

// InsideRoot reports whether p is inside root. Both paths must be resolved.
func InsideRoot(root, p string) bool {
	rel, err := filepath.Rel(root, p)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// insideRootFold is InsideRoot for checks that refuse: where the filesystem
// ignores case, so does it. Checks that allow stay exact.
func insideRootFold(root, p string) bool {
	sep := string(filepath.Separator)
	fold := func(p string) string {
		elems := strings.Split(p, sep)
		for i := range elems {
			elems[i] = platform.FoldName(elems[i])
		}
		return strings.Join(elems, sep)
	}

	return InsideRoot(fold(root), fold(p))
}

// IsSensitive reports whether p is on the sensitive-path deny list. This is a
// small static check; a command that opens the path itself can evade it.
func IsSensitive(p string) bool {
	for _, elem := range strings.Split(filepath.ToSlash(p), "/") {
		if sensitiveName(elem) {
			return true
		}
		// A file named like a flag (--from-file=.env) turns into that flag
		// when a glob such as "diff *" expands it.
		if strings.HasPrefix(elem, "-") && mentionsSensitive(elem) {
			return true
		}
	}
	return false
}

func sensitiveName(elem string) bool {
	elem = platform.FoldName(elem)
	for _, dir := range []string{".ssh", ".gnupg", ".password-store"} {
		if elem == platform.FoldName(dir) {
			return true
		}
	}
	return strings.HasPrefix(elem, platform.FoldName(".env"))
}

// mentionsSensitive reports whether a sensitive name sits at the end of s, as
// a flag value does in --from-file=.env or -f.env.
func mentionsSensitive(s string) bool {
	for i := range len(s) {
		if s[i] == '.' && sensitiveName(s[i:]) {
			return true
		}
	}
	return false
}

// BashArgsMap builds the argument map shown to the user.
func BashArgsMap(args BashArgs) map[string]any {
	m := map[string]any{"command": args.Command}
	if args.Description != "" {
		m["description"] = args.Description
	}
	if args.TimeoutMs > 0 {
		m["timeout_ms"] = args.TimeoutMs
	}
	return m
}

// AskContent describes why a command needs approval and which paths it touches.
func AskContent(actions []Action, why string) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "asked because it %s\n", why)
	for _, a := range actions {
		fmt.Fprintf(&sb, "    in %s: %s  [%s]\n", a.Dir, strings.Join(a.Argv, " "), ClassNames(a.Class))
		for _, p := range a.Paths {
			fmt.Fprintf(&sb, "        %s  (%s)\n", p.Path, ClassNames(p.Mode))
		}
	}
	return sb.String()
}

func ClassNames(c Class) string {
	var names []string
	for _, n := range []struct {
		c Class
		s string
	}{{Read, "read"}, {Write, "write"}, {Delete, "delete"}, {Network, "network"}, {Exec, "exec"}} {
		if c&n.c != 0 {
			names = append(names, n.s)
		}
	}
	if len(names) == 0 {
		return "none"
	}
	return strings.Join(names, "+")
}

type AuditRecord struct {
	Time     string   `json:"time"`
	Command  string   `json:"command"`
	Dir      string   `json:"dir"`
	Actions  []Action `json:"actions,omitempty"`
	Decision string   `json:"decision"` // allow | deny | exit
	By       string   `json:"by,omitempty"`
	Reason   string   `json:"reason,omitempty"`
	ExitCode *int     `json:"exit_code,omitempty"`
}

func WriteAudit(path string, rec AuditRecord) error {
	rec.Time = time.Now().UTC().Format(time.RFC3339Nano)
	line, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.Write(append(line, '\n'))
	return err
}

// execBash runs the command with bash -c (the same dialect the classifier
// parsed), with a scrubbed env, no stdin, a timeout, and capped output.
func ExecBash(command, dir string, timeout time.Duration) (string, int) {
	return ExecBashContext(context.Background(), command, dir, timeout)
}

// ExecBashContext is ExecBash bound to parent: cancelling parent (a user
// interrupt) kills the whole process group, the same way the timeout does.
func ExecBashContext(parentCtx context.Context, command, dir string, timeout time.Duration) (string, int) {
	return ExecBashEnv(parentCtx, command, dir, CleanEnv(), timeout)
}

// ExecBashEnv is ExecBashContext with env as bash's environment.
func ExecBashEnv(parentCtx context.Context, command, dir string, env []string, timeout time.Duration) (string, int) {
	argv, bashEnv, err := platform.BashCommand(command)
	if err != nil {
		return "failed to start: " + err.Error(), -1
	}

	return ExecContext(parentCtx, argv, dir, append(env, bashEnv...), timeout)
}

// ExecContext runs argv (a whole command line, not shell text) in dir with env
// through the same exec path as ExecBash: capped output, timeout, and the
// whole process group killed on either. files become fd 3 and up in the
// command. Secure Mode uses it to run bubblewrap.
func ExecContext(parentCtx context.Context, argv []string, dir string, env []string, timeout time.Duration, files ...*os.File) (string, int) {
	return ExecStarted(parentCtx, timeout, func(ctx context.Context, out *os.File) (Running, error) {
		cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
		cmd.Dir = dir
		cmd.Env = env
		cmd.Stdin = nil
		cmd.ExtraFiles = files
		cmd.Stdout, cmd.Stderr = out, out

		return StartCommand(cmd)
	})
}

// StartCommand starts cmd, made with ExecStarted's context, so that it and
// what it started can be killed together.
func StartCommand(cmd *exec.Cmd) (Running, error) {
	kill, release, err := platform.StartTree(cmd)
	if err != nil {
		return Running{}, err
	}

	return Running{Kill: kill, Release: release, Wait: func() int { return exitCode(cmd.Wait()) }}, nil
}

func exitCode(waitErr error) int {
	var ee *exec.ExitError
	switch {
	case waitErr == nil:
		return 0
	case errors.As(waitErr, &ee):
		return ee.ExitCode()
	}

	return -1
}

// Running is a command that ExecStarted follows.
type Running struct {
	Wait    func() int   // waits for the command to exit and returns its exit code
	Kill    func() error // ends the command and what it started
	Release func()       // frees what Kill needs, after Wait and the end of the output
}

// ExecStarted runs what start starts, for commands that take more than an
// exec.Cmd. start gets the file that takes the command's output, which it must
// not use once Wait returned, and a context: when that ends, from the timeout or an interrupt,
// the command has to be killed.
//
// The output ends when no process has it open any more, so the command's exit
// alone does not end it. Where a command must not leave anything running, Wait
// kills the rest before it returns.
func ExecStarted(parentCtx context.Context, timeout time.Duration, start func(ctx context.Context, out *os.File) (Running, error)) (string, int) {
	ctx, cancel := context.WithTimeout(parentCtx, timeout)
	defer cancel()

	// one pipe for stdout+stderr so we can stop reading at the cap
	pr, pw, err := os.Pipe()
	if err != nil {
		return "failed to start: " + err.Error(), -1
	}
	defer pr.Close()
	cmd, err := start(ctx, pw)
	if err != nil {
		pw.Close()
		return "failed to start: " + err.Error(), -1
	}
	defer cmd.Release()

	exited := make(chan int, 1)
	go func() {
		code := cmd.Wait()
		if ctx.Err() != nil {
			_ = cmd.Kill() // again: on macOS the first can miss a child that is just being forked
		}
		pw.Close()
		exited <- code
	}()

	// In Casual Mode a background process that escapes the process group can
	// keep this pipe open past the timeout. In Secure Mode every process of
	// the command goes down with it: on Linux bwrap runs with its own pid
	// namespace and --die-with-parent, elsewhere Wait sees to it.
	buf, _ := io.ReadAll(io.LimitReader(pr, MaxOutput+1))
	truncated := len(buf) > MaxOutput
	if truncated {
		buf = buf[:MaxOutput]
		_ = cmd.Kill()
	}
	code := <-exited

	text := string(buf)
	if truncated {
		text += fmt.Sprintf("\n[output truncated at %d bytes, command killed]", MaxOutput)
	}
	switch {
	case parentCtx.Err() != nil:
		text += "\n[interrupted by user, command killed]"
	case ctx.Err() == context.DeadlineExceeded:
		text += fmt.Sprintf("\n[timed out after %s]", timeout)
	}
	return fmt.Sprintf("%s\n[exit code %d]", text, code), code
}

// CleanEnv passes only the variables a normal command needs, keeping API keys
// and tokens out of the model's commands. HOME stays real so ~ expands normally.
// Windows programs need more of the system's own variables, see SystemEnv.
func CleanEnv() []string {
	var env []string
	for _, k := range []string{"PATH", "HOME", "USER", "LANG", "LC_ALL", "TERM", "TMPDIR"} {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	return append(env, platform.SystemEnv()...)
}
