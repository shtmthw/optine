package harnessSandbox

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/shtmthw/optine/internal/harnessPermissions"
	"github.com/shtmthw/optine/internal/harnessProxy"
)

// On Linux a command runs under bubblewrap, with the overlay of B over A
// mounted at the workspace's own path. The kernel writes B.

// systemBwrap is tried before $PATH; a variable so tests can fake a missing
// or broken bubblewrap.
var systemBwrap = "/usr/bin/bwrap"

// Check reports whether Secure Mode can run here, and returns the bwrap
// binary and its version. It trusts no version number: after the static
// checks it launches a real sandbox with the overlay and checks that a write
// landed in the upper dir and not in the lower one.
func Check() (bwrap, version string, err error) {
	if err := checkSeccomp(); err != nil {
		return "", "", err
	}

	bwrap = systemBwrap // prefer the distribution's bwrap
	if fi, err := os.Stat(bwrap); err != nil || fi.Mode()&0o111 == 0 {
		if bwrap, err = exec.LookPath("bwrap"); err != nil {
			return "", "", errors.New("secure mode is unavailable: bubblewrap (bwrap) is not installed; install it with your package manager, e.g. pacman -S bubblewrap, apt install bubblewrap or dnf install bubblewrap")
		}
	}

	out, err := exec.Command(bwrap, "--version").Output()
	if err != nil {
		return "", "", fmt.Errorf("secure mode is unavailable: %s --version failed: %v", bwrap, err)
	}
	version = strings.TrimSpace(string(out))

	help, _ := exec.Command(bwrap, "--help").CombinedOutput()
	if !strings.Contains(string(help), "--overlay-src") {
		return "", "", fmt.Errorf("secure mode is unavailable: %s (%s) cannot mount overlays; bubblewrap 0.10 or newer is needed", bwrap, version)
	}

	if sysctl("kernel/unprivileged_userns_clone") == "0" {
		return "", "", errors.New("secure mode is unavailable: unprivileged user namespaces are disabled (kernel.unprivileged_userns_clone=0)")
	}
	if sysctl("user/max_user_namespaces") == "0" {
		return "", "", errors.New("secure mode is unavailable: user namespaces are disabled (user.max_user_namespaces=0)")
	}

	if err := probe(bwrap); err != nil {
		return "", "", err
	}

	return bwrap, version, nil
}

func sysctl(name string) string {
	data, err := os.ReadFile("/proc/sys/" + name)
	if err != nil {
		return ""
	}

	return strings.TrimSpace(string(data))
}

// probe launches the full sandbox profile once over a throwaway lower and
// upper dir, on the same filesystem the real staging dirs use.
func probe(bwrap string) error {
	sandboxes := harnessPermissions.ConfigSubdir(harnessPermissions.SandboxesDirName)
	if sandboxes == "" {
		return errors.New("secure mode is unavailable: optine config dir unavailable")
	}
	if err := os.MkdirAll(sandboxes, 0o700); err != nil {
		return fmt.Errorf("secure mode is unavailable: %w", err)
	}

	dir, err := os.MkdirTemp(sandboxes, ".probe-")
	if err != nil {
		return fmt.Errorf("secure mode is unavailable: %w", err)
	}
	defer removeTree(dir)

	sb := &Sandbox{Tool: bwrap, Cache: filepath.Join(dir, "cache")}
	lower, upper, work := filepath.Join(dir, "lower"), filepath.Join(dir, "upper"), filepath.Join(dir, "work")
	for _, d := range []string{lower, upper, work, sb.Cache} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return fmt.Errorf("secure mode is unavailable: %w", err)
		}
	}
	if err := os.WriteFile(filepath.Join(lower, "probe.txt"), []byte("lower\n"), 0o600); err != nil {
		return fmt.Errorf("secure mode is unavailable: %w", err)
	}

	argv := append(sb.args(lower, upper, work, "", ""), "--chdir", lower, "bash", "-c", "cat probe.txt >/dev/null && echo staged > probe.txt")
	text, code := launch(context.Background(), argv, lower, harnessPermissions.CleanEnv(), 20*time.Second)

	staged, _ := os.ReadFile(filepath.Join(upper, "probe.txt"))
	original, _ := os.ReadFile(filepath.Join(lower, "probe.txt"))
	if code == 0 && string(staged) == "staged\n" && string(original) == "lower\n" {
		return nil
	}

	msg := fmt.Sprintf("secure mode is unavailable: a test sandbox with %s failed to start or to stage a write.\n%s", bwrap, strings.TrimSpace(text))
	if sysctl("kernel/apparmor_restrict_unprivileged_userns") == "1" {
		msg += "\nAppArmor blocks unprivileged user namespaces here (kernel.apparmor_restrict_unprivileged_userns=1, the Ubuntu 24.04+ default); give bwrap an AppArmor profile that allows userns."
	}
	msg += "\noverlayfs inside a user namespace needs Linux 5.11 or newer, and a filesystem for the config dir that supports user.* xattrs."

	return errors.New(msg)
}

func runHelper(args []string) (code int, ok bool) {
	if args[0] != harnessProxy.RelayArg {
		return 0, false
	}

	return harnessProxy.Relay(args[1:]), true
}

// prepare makes overlayfs's scratch dir.
func (sb *Sandbox) prepare() error {
	sb.Work = filepath.Join(sb.Dir, "work")

	return os.MkdirAll(sb.Work, 0o700)
}

// Notes tells the model what else to expect in the sandbox.
func (sb *Sandbox) Notes() string { return "" }

// systemPaths are the paths outside home that the sandbox can read.
func systemPaths() []string { return slices.Concat(systemDirs, etcEntries) }

// Exec runs command in the sandbox with the workspace overlay mounted, through
// the same exec path as Casual Mode bash (timeout, process-group kill, output
// cap). Its network is the proxy, reached through the relay.
//
// The relay is this binary (os.Executable), see RunHelper.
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
	a := []string{sb.Tool,
		"--unshare-user", "--unshare-pid", "--unshare-ipc", "--unshare-net", "--unshare-uts", "--unshare-cgroup-try",
		"--disable-userns", "--die-with-parent", "--new-session",
		"--seccomp", seccompFD,
		"--proc", "/proc", "--dev", "/dev", "--tmpfs", "/tmp",
	}

	a = append(a, systemMounts()...)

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

// systemMounts mounts the system dirs and /etc entries read-only.
func systemMounts() []string {
	var a []string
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

	return a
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
		env = append(env, cacheEnv(filepath.Join(home, ".cache"))...)
	}

	return env
}
