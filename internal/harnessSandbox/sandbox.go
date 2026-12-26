// Package harnessSandbox is Secure Mode: bash runs in a sandbox that cannot
// write the real workspace (A), so every change the agent makes lands in a
// staging dir (B) outside it. Nothing reaches A until the user reviews it and
// accepts it (see Review and Merge).
//
// On Linux the sandbox is bubblewrap with an overlay of B over A. macOS and
// Windows have no overlay to mount: there a command works in a copy of B over
// A, and optine stages what it changed (see mirror). The rest of the package
// knows only A and B, and is the same everywhere.
//
// Each bash command is its own sandbox; B persists between commands.
// Everything that reads or writes B holds the sandbox's lock, so at most one
// command runs at a time and B never changes under it.
package harnessSandbox

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/shtmthw/optine/internal/harnessPermissions"
	"github.com/shtmthw/optine/internal/platform"
)

// Sandbox is Secure Mode for one session.
type Sandbox struct {
	Session   string   // the session it belongs to
	Root      string   // A: the real workspace, symlinks resolved
	Dir       string   // <config dir>/sandboxes/<session>
	Upper     string   // B: the staged changes
	Work      string   // Linux: overlayfs's own scratch dir, on B's filesystem
	Cache     string   // tool caches, kept between commands
	Tool      string   // what isolates the commands: the bubblewrap binary, or its counterpart
	Version   string   // its name and version, for the user
	ReadOnly  []string // extra read-only paths from home that exist
	Localhost bool     // macOS, Windows: commands may use this machine's own ports

	copy *mirror // macOS, Windows: where commands run

	mu sync.Mutex // held while a command runs and while B is read or changed
}

var (
	activeMu sync.Mutex
	active   *Sandbox
)

// Active returns the running sandbox, or nil in Casual Mode.
func Active() *Sandbox {
	activeMu.Lock()
	defer activeMu.Unlock()
	return active
}

// Deactivate stops routing tools through the sandbox, when its session is
// left. It does not turn Secure Mode off for that session.
func Deactivate() { activate(nil) }

// activate makes sb the active sandbox and cleans up after the one before.
func activate(sb *Sandbox) {
	activeMu.Lock()
	old := active
	active = sb
	activeMu.Unlock()

	if old != nil {
		old.mu.Lock()
		defer old.mu.Unlock()
		if old.copy != nil {
			old.copy.close()
			old.copy = nil
		}
	}
}

// Enable checks the platform and makes session's sandbox the active one.
// It fails closed: any reason the sandbox cannot be built is an error, and
// bash is never run unsandboxed instead.
func Enable(session, workspace string) (*Sandbox, error) {
	if session == "" || session != filepath.Base(session) || strings.HasPrefix(session, ".") {
		return nil, fmt.Errorf("secure mode: invalid session id %q", session)
	}

	bs, err := harnessPermissions.NewBashSession(workspace, "")
	if err != nil {
		return nil, fmt.Errorf("secure mode: %w", err)
	}
	root := bs.Root

	sandboxes := harnessPermissions.ConfigSubdir(harnessPermissions.SandboxesDirName)
	if sandboxes == "" {
		return nil, errors.New("secure mode: optine config dir unavailable")
	}
	configDir := filepath.Dir(sandboxes)
	if real, err := platform.EvalSymlinks(configDir); err == nil {
		configDir = real
	}
	// overlayfs refuses overlapping layers, and B or the allowlist inside the
	// workspace would be in the sandbox's reach.
	if harnessPermissions.InsideRoot(root, configDir) || harnessPermissions.InsideRoot(configDir, root) {
		return nil, fmt.Errorf("secure mode: the workspace %s and optine's config dir %s overlap", root, configDir)
	}

	cfg, err := loadConfig()
	if err != nil {
		return nil, err
	}
	readOnly, err := readOnlyPaths(cfg.ReadOnly, root)
	if err != nil {
		return nil, err
	}

	tool, version, err := Check()
	if err != nil {
		return nil, err
	}

	dir := filepath.Join(sandboxes, session)
	sb := &Sandbox{
		Session:   session,
		Root:      root,
		Dir:       dir,
		Upper:     filepath.Join(dir, "upper"),
		Cache:     filepath.Join(dir, "cache"),
		Tool:      tool,
		Version:   version,
		ReadOnly:  readOnly,
		Localhost: cfg.Localhost,
	}
	for _, d := range []string{sb.Upper, sb.Cache} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return nil, fmt.Errorf("secure mode: %w", err)
		}
	}
	// The sandbox's rules are about real paths.
	if sb.Cache, err = platform.EvalSymlinks(sb.Cache); err != nil {
		return nil, fmt.Errorf("secure mode: %w", err)
	}
	if err := sb.prepare(); err != nil {
		if sb.copy != nil {
			sb.copy.close()
		}
		return nil, fmt.Errorf("secure mode: %w", err)
	}
	activate(sb)

	return sb, nil
}

// runInCopy brings the copy of the workspace up to date, has start run the
// command there and stages what it changed.
func (sb *Sandbox) runInCopy(ctx context.Context, command string, start func(command string) (string, int)) (string, int) {
	m := sb.copy
	if m == nil {
		return "not run: the sandbox was closed", -1
	}

	skipped, err := m.sync(ctx, sb.FS().(view))
	if err == nil {
		err = m.clearScratch()
	}
	if err != nil {
		return "not run: cannot prepare the sandbox's copy of the workspace: " + err.Error(), -1
	}

	text, code := start(m.paths.toRun(command))
	text = m.paths.toHost(text)

	if len(skipped) > 0 {
		text += fmt.Sprintf("\n[not in the sandbox, because they could not be read: %s]", summary(skipped))
	}
	if err := m.harvest(sb); err != nil {
		text += "\n[some changes of this command could not be staged: " + err.Error() + "]"
		if code == 0 {
			code = -1
		}
	}

	return text, code
}

// summary lists the first few names.
func summary(names []string) string {
	const most = 10
	if len(names) <= most {
		return strings.Join(names, ", ")
	}

	return fmt.Sprintf("%s and %d more", strings.Join(names[:most], ", "), len(names)-most)
}

// cacheEnv keeps every tool's cache in dir.
func cacheEnv(dir string) []string {
	return []string{
		"XDG_CACHE_HOME=" + dir,
		"GOCACHE=" + filepath.Join(dir, "go-build"),
		"GOMODCACHE=" + filepath.Join(dir, "go-mod"),
		"npm_config_cache=" + filepath.Join(dir, "npm"),
		"YARN_CACHE_FOLDER=" + filepath.Join(dir, "yarn"),
		"BUN_INSTALL_CACHE_DIR=" + filepath.Join(dir, "bun"),
		"PIP_CACHE_DIR=" + filepath.Join(dir, "pip"),
		"CARGO_HOME=" + filepath.Join(dir, "cargo"),
	}
}

func homeDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	if real, err := platform.EvalSymlinks(home); err == nil {
		return real
	}

	return home
}
