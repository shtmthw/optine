// Package harnessSandbox is Secure Mode: bash runs under bubblewrap with the
// real workspace (A) as the read-only lower layer of an overlay, so every
// change the agent makes lands in a staging dir (B) outside the workspace.
// Nothing reaches A until the user reviews it and accepts it (see Review and
// Merge).
//
// Each bash command is its own sandbox and mounts the overlay only for its
// own lifetime; B persists between commands. Everything that reads or
// writes B holds the sandbox's lock, so at most one overlay uses B at a time
// and B is never changed while it is mounted.
package harnessSandbox

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/shtmthw/optine/internal/harnessPermissions"
	"github.com/shtmthw/optine/internal/harnessProxy"
)

// Sandbox is Secure Mode for one session.
type Sandbox struct {
	Session  string   // the session it belongs to
	Root     string   // A: the real workspace, symlinks resolved
	Dir      string   // <config dir>/sandboxes/<session>
	Upper    string   // B: the staged changes, the overlay's upper dir
	Work     string   // overlayfs's own scratch dir, on B's filesystem
	Cache    string   // tool caches, mounted at ~/.cache inside the sandbox
	Bwrap    string   // the bubblewrap binary
	Version  string   // `bwrap --version`
	ReadOnly []string // extra read-only paths from home that exist

	mu sync.Mutex // held while B is mounted, read or changed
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
func Deactivate() {
	activeMu.Lock()
	defer activeMu.Unlock()
	active = nil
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
	if real, err := filepath.EvalSymlinks(configDir); err == nil {
		configDir = real
	}
	// overlayfs refuses overlapping layers, and B or the allowlist inside the
	// workspace would be writable from the sandbox.
	if harnessPermissions.InsideRoot(root, configDir) || harnessPermissions.InsideRoot(configDir, root) {
		return nil, fmt.Errorf("secure mode: the workspace %s and optine's config dir %s overlap", root, configDir)
	}

	readOnly, err := readOnlyPaths(root)
	if err != nil {
		return nil, err
	}

	bwrap, version, err := Check()
	if err != nil {
		return nil, err
	}

	dir := filepath.Join(sandboxes, session)
	sb := &Sandbox{
		Session:  session,
		Root:     root,
		Dir:      dir,
		Upper:    filepath.Join(dir, "upper"),
		Work:     filepath.Join(dir, "work"),
		Cache:    filepath.Join(dir, "cache"),
		Bwrap:    bwrap,
		Version:  version,
		ReadOnly: readOnly,
	}
	for _, d := range []string{sb.Upper, sb.Work, sb.Cache} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return nil, fmt.Errorf("secure mode: %w", err)
		}
	}

	activeMu.Lock()
	active = sb
	activeMu.Unlock()

	return sb, nil
}

// Exec runs command in the sandbox with the workspace overlay mounted, through
// the same exec path as Casual Mode bash (timeout, process-group kill, output
// cap). Its network is the proxy, reached through the relay.
//
// The relay is this binary (os.Executable). A test binary that runs Exec must
// hand harnessProxy.RelayArg to harnessProxy.Relay in its TestMain.
func (sb *Sandbox) Exec(ctx context.Context, command string, timeout time.Duration) (string, int) {
	sb.mu.Lock()
	defer sb.mu.Unlock()

	socket, err := harnessProxy.SecureSocket()
	if err != nil {
		return "not run: " + err.Error(), -1
	}
	exe, err := os.Executable()
	if err != nil {
		return "not run: cannot find the optine binary for the network relay: " + err.Error(), -1
	}

	argv := sb.args(sb.Root, sb.Upper, sb.Work, exe, socket)
	argv = append(argv, "--chdir", relayDir, relayBin, harnessProxy.RelayArg, relaySocket, harnessProxy.RelayAddr, sb.Root, "--", "bash", "-c", command)

	return launch(ctx, argv, sb.Root, sb.env(), timeout)
}

// launch runs a bwrap command line from args with the seccomp filter it names.
func launch(ctx context.Context, argv []string, dir string, env []string, timeout time.Duration) (string, int) {
	filter, err := seccompFile()
	if err != nil {
		return "not run: cannot set up the system call filter: " + err.Error(), -1
	}
	defer filter.Close()

	return harnessPermissions.ExecContext(ctx, argv, dir, env, timeout, filter)
}

// Paths of the relay inside the sandbox.
const (
	relayDir    = "/run/optine"
	relayBin    = relayDir + "/optine"
	relaySocket = relayDir + "/proxy.sock"
)

// systemDirs are mounted read-only, or recreated as the same symlinks.
var systemDirs = []string{"/usr", "/bin", "/sbin", "/lib", "/lib32", "/lib64"}

// etcEntries are the /etc files tools need: users, name service setup, the
// dynamic linker cache, time zone and the CA certificates HTTPS verifies
// against through the proxy.
var etcEntries = []string{
	"/etc/ssl", "/etc/ca-certificates", "/etc/pki", "/etc/crypto-policies",
	"/etc/passwd", "/etc/group", "/etc/nsswitch.conf", "/etc/hosts",
	"/etc/localtime", "/etc/ld.so.cache", "/etc/ld.so.conf", "/etc/ld.so.conf.d",
	"/etc/alternatives", "/etc/mime.types", "/etc/protocols", "/etc/services",
	"/etc/os-release",
}

// args is the bwrap command line up to the command itself. The overlay of
// lower over upper is mounted at root, the workspace's real path, so
// absolute paths work the same inside. exe and socket are bound in for the
// relay when set. The caller adds --chdir and runs it with launch, which
// passes the seccomp filter.
//
// Never bound: the optine config dir, B other than through the overlay, and
// anything in home except the configured read-only paths. Home itself is an
// empty tmpfs.
func (sb *Sandbox) args(root, upper, work, exe, socket string) []string {
	a := []string{sb.Bwrap,
		"--unshare-user", "--unshare-pid", "--unshare-ipc", "--unshare-net", "--unshare-uts", "--unshare-cgroup-try",
		"--disable-userns", "--die-with-parent", "--new-session",
		"--seccomp", seccompFD,
		"--proc", "/proc", "--dev", "/dev", "--tmpfs", "/tmp",
	}

	for _, d := range systemDirs {
		fi, err := os.Lstat(d)
		switch {
		case err != nil:
		case fi.Mode()&os.ModeSymlink != 0:
			if target, err := os.Readlink(d); err == nil {
				a = append(a, "--symlink", target, d)
			}
		case fi.IsDir():
			a = append(a, "--ro-bind", d, d)
		}
	}
	for _, e := range etcEntries {
		a = append(a, "--ro-bind-try", e, e)
	}

	if home := homeDir(); home != "" {
		a = append(a, "--tmpfs", home)
		if raw, err := os.UserHomeDir(); err == nil && raw != home {
			a = append(a, "--symlink", home, raw) // $HOME itself is a symlink
		}
		for _, p := range sb.ReadOnly {
			a = append(a, "--ro-bind", p, p)
		}
		a = append(a, "--bind", sb.Cache, filepath.Join(home, ".cache"))
	}

	if exe != "" && socket != "" {
		a = append(a, "--ro-bind", exe, relayBin, "--ro-bind", socket, relaySocket)
	}

	// Everything not mounted writable above (/tmp, home's tmpfs, the cache
	// and the overlay) is read-only, including the sandbox's own root.
	return append(a, "--overlay-src", root, "--overlay", upper, work, root, "--remount-ro", "/")
}

// env is CleanEnv with TMPDIR on the sandbox's own /tmp, the proxy variables
// pointing at the relay, and every tool cache under the sandbox's cache dir.
func (sb *Sandbox) env() []string {
	var env []string
	for _, kv := range harnessPermissions.CleanEnv() {
		if !strings.HasPrefix(kv, "TMPDIR=") {
			env = append(env, kv)
		}
	}
	env = append(env, "TMPDIR=/tmp")
	env = append(env, harnessProxy.Env("http://"+harnessProxy.RelayAddr)...)

	if home := homeDir(); home != "" {
		cache := filepath.Join(home, ".cache")
		env = append(env,
			"XDG_CACHE_HOME="+cache,
			"GOCACHE="+filepath.Join(cache, "go-build"),
			"GOMODCACHE="+filepath.Join(cache, "go-mod"),
			"npm_config_cache="+filepath.Join(cache, "npm"),
			"YARN_CACHE_FOLDER="+filepath.Join(cache, "yarn"),
			"BUN_INSTALL_CACHE_DIR="+filepath.Join(cache, "bun"),
			"PIP_CACHE_DIR="+filepath.Join(cache, "pip"),
			"CARGO_HOME="+filepath.Join(cache, "cargo"),
		)
	}

	return env
}

func homeDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	if real, err := filepath.EvalSymlinks(home); err == nil {
		return real
	}

	return home
}
