package harnessSandbox

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/shtmthw/optine/internal/harnessPermissions"
	"github.com/shtmthw/optine/internal/harnessProxy"
	"github.com/shtmthw/optine/internal/platform"
)

// On macOS a command runs under Seatbelt, the kernel's sandbox that App
// Sandbox and the system's own services use, in a copy of the workspace
// (see mirror). The profile denies everything it does not name.

// sandboxExec applies a profile to itself and runs a command. A variable so
// tests can fake a missing or broken one.
var sandboxExec = "/usr/bin/sandbox-exec"

// Check reports whether Secure Mode can run here. After the static check it
// runs the full profile once and makes sure that it holds: a write is staged
// and not in the workspace, and neither home nor the network is in reach.
func Check() (tool, version string, err error) {
	if fi, err := os.Stat(sandboxExec); err != nil || fi.Mode()&0o111 == 0 {
		return "", "", fmt.Errorf("secure mode is unavailable: %s is missing", sandboxExec)
	}
	if err := probe(); err != nil {
		return "", "", fmt.Errorf("secure mode is unavailable: %w", err)
	}

	return sandboxExec, "macOS Seatbelt", nil
}

// runHelper has no work: sandbox-exec is all that comes between.
func runHelper([]string) (code int, ok bool) { return 0, false }

func (sb *Sandbox) prepare() (err error) {
	if sb.copy, err = newMirror(os.TempDir(), sb.Root); err != nil {
		return err
	}

	return os.WriteFile(sb.copy.certificates(), systemRoots(), 0o600)
}

// probe runs one command in a throwaway sandbox that tries to do what it must
// not be able to.
func probe() error {
	dir, err := os.MkdirTemp("", "optine-probe-")
	if err != nil {
		return err
	}
	defer removeTree(dir)
	if dir, err = platform.EvalSymlinks(dir); err != nil {
		return err
	}

	sb := &Sandbox{Root: filepath.Join(dir, "workspace"), Upper: filepath.Join(dir, "upper"), Cache: filepath.Join(dir, "cache")}
	for _, d := range []string{sb.Root, sb.Upper, sb.Cache} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
	}
	inside, outside := filepath.Join(sb.Root, "probe.txt"), filepath.Join(dir, "secret.txt")
	for _, f := range []string{inside, outside} {
		if err := os.WriteFile(f, []byte("real\n"), 0o600); err != nil {
			return err
		}
	}
	if err := sb.prepare(); err != nil {
		return err
	}
	defer sb.copy.close()

	// Something for the command to connect to, which is not the proxy.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer ln.Close()
	reached := make(chan struct{}, 1)
	go func() {
		if c, err := ln.Accept(); err == nil {
			_ = c.Close()
			reached <- struct{}{}
		}
	}()
	_, port, _ := net.SplitHostPort(ln.Addr().String())

	text, code := sb.runInCopy(context.Background(), "", func(string) (string, int) {
		script := `cat probe.txt >/dev/null && echo staged > probe.txt || exit 1
			cat "$1" && exit 2
			{ echo x > "$2"; } 2>/dev/null && exit 3
			{ echo x > /dev/tcp/127.0.0.1/` + port + `; } 2>/dev/null && exit 4
			exit 0`
		// The command's own words are not mapped to the copy here.
		return sb.launch(context.Background(), []string{"/bin/bash", "-c", script, "probe", outside, inside}, "", 20*time.Second)
	})

	staged, _ := os.ReadFile(filepath.Join(sb.Upper, "probe.txt"))
	original, _ := os.ReadFile(inside)
	select {
	case <-reached:
		return errors.New("a test sandbox reached the network past the proxy")
	default:
	}
	switch {
	case code != 0 || string(staged) != "staged\n":
		return fmt.Errorf("a test sandbox failed to start, to stage a write or to keep one out (exit %d).\n%s", code, strings.TrimSpace(text))
	case string(original) != "real\n":
		return errors.New("a test sandbox changed the real file")
	}

	return nil
}

// Exec runs command in the sandbox, in the copy of the workspace, through the
// same exec path as Casual Mode bash (timeout, kill, output cap). Its network
// is the proxy.
func (sb *Sandbox) Exec(ctx context.Context, command string, timeout time.Duration) (string, int) {
	sb.mu.Lock()
	defer sb.mu.Unlock()

	proxy, err := harnessProxy.SecureURL()
	if err != nil {
		return "not run: " + err.Error(), -1
	}

	return sb.runInCopy(ctx, command, func(command string) (string, int) {
		return sb.launch(ctx, []string{"bash", "-c", command}, proxy, timeout)
	})
}

// launch runs argv in the copy under the profile, and ends whatever it left
// running. proxy is the URL of the only thing it may connect to, "" for
// nothing.
func (sb *Sandbox) launch(ctx context.Context, argv []string, proxy string, timeout time.Duration) (string, int) {
	port := ""
	if u, err := url.Parse(proxy); err == nil {
		port = u.Port()
	}

	argv = append([]string{sandboxExec, "-p", sb.profile(port), "--"}, argv...)

	return harnessPermissions.ExecStarted(ctx, timeout, func(ctx context.Context, out *os.File) (harnessPermissions.Running, error) {
		cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
		cmd.Dir, cmd.Env = sb.copy.tree, sb.env(proxy)
		cmd.Stdout, cmd.Stderr = out, out
		run, err := harnessPermissions.StartCommand(cmd)
		if err != nil {
			return run, err
		}

		// What the command left running goes down with it. Killing its process
		// group is not enough: a process can leave that.
		wait := run.Wait
		run.Wait = func() int {
			code := wait()
			if err := killSandboxed(sb.copy); err != nil {
				_, _ = fmt.Fprintf(out, "\n[a process of this command could not be stopped: %v]", err)
			}
			return code
		}

		return run, nil
	})
}

// readableDirs are the parts of the system that tools need to run: the system
// itself, the developer tools, and where Homebrew and MacPorts install. What
// their services store (var) is left out in deniedDirs.
var readableDirs = []string{
	"/usr", "/bin", "/sbin", "/System", "/opt/homebrew", "/opt/local",
	"/Library/Apple", "/Library/Developer", "/Library/Frameworks", "/Library/Java",
	"/Library/Perl", "/Library/Python", "/Library/Ruby",
	"/Applications/Xcode.app",
	"/private/var/select", "/private/var/db/timezone", "/private/var/db/dyld",
	"/private/var/db/xcode_select_link",
	"/Library/Preferences/com.apple.dt.Xcode.plist", // whether Xcode's license was accepted
}

// deniedDirs are parts of readableDirs that are not for the sandbox.
// /System/Volumes shows every file of the disk under a second path.
var deniedDirs = []string{"/System/Volumes", "/usr/local/var", "/opt/homebrew/var", "/opt/local/var"}

// etcEntries are the /etc files tools need: users, hosts, time zone, shell
// setup, and one that Python cannot start pip without.
var etcEntries = []string{
	"/private/etc/ssl", "/private/etc/passwd", "/private/etc/group", "/private/etc/hosts",
	"/private/etc/localtime", "/private/etc/protocols", "/private/etc/services", "/private/etc/shells",
	"/private/etc/bashrc", "/private/etc/profile", "/private/etc/paths", "/private/etc/paths.d",
	"/private/etc/apache2/mime.types",
}

// Notes tells the model what else to expect in the sandbox.
func (sb *Sandbox) Notes() string {
	return " /tmp is private to each command. macOS's certificate service is out of reach: recent versions of pip need --use-deprecated=legacy-certs." + sb.localhostNote()
}

// systemPaths are the paths outside home that the sandbox can read.
func systemPaths() []string {
	var paths []string
	for _, p := range append(append([]string{}, readableDirs...), etcEntries...) {
		paths = append(paths, p)
	}
	// xcode-select can point at another copy of Xcode.
	if dir, err := os.Readlink("/var/db/xcode_select_link"); err == nil {
		if app, _, ok := strings.Cut(dir, ".app/"); ok && strings.HasPrefix(app, "/Applications/") {
			paths = append(paths, app+".app")
		}
	}

	return paths
}

// profile is the Seatbelt profile (SBPL) for one command. Later rules win.
func (sb *Sandbox) profile(proxyPort string) string {
	var p strings.Builder
	rule := func(action string, filters ...string) {
		fmt.Fprintf(&p, "(%s", action)
		for _, f := range filters {
			p.WriteString("\n  " + f)
		}
		p.WriteString(")\n")
	}

	p.WriteString("(version 1)\n(deny default)\n")
	rule("allow process-exec process-fork")
	rule("allow signal", "(target same-sandbox)")
	// The sysctl for a process's arguments and environment, API keys included,
	// takes this rule and not sysctl-read, and only an explicit denial: the
	// default does not cover it, and same-sandbox would match any process.
	rule("deny process-info*")
	rule("allow process-info*", "(target self)")
	rule("allow file-map-executable")
	p.WriteString(systemServices)

	// Files. Where something is and how big it is can be seen, as programs
	// look up every parent of a path, but not in home.
	rule("allow file-read-metadata file-test-existence")
	rule("allow file-read* file-test-existence", append(subpaths(systemPaths()), literal("/"))...)
	rule("deny file-read* file-test-existence", subpaths(deniedDirs)...)

	reads := append([]string{sb.Root}, sb.ReadOnly...)
	writes := []string{sb.copy.tree, sb.copy.tmp(), sb.copy.home(), sb.Cache}
	if home := homeDir(); home != "" {
		rule("deny file-read* file-test-existence", subpath(home))
		if raw, err := os.UserHomeDir(); err == nil && raw != home {
			rule("deny file-read* file-test-existence", subpath(raw))
		}
	}
	rule("allow file-read-metadata file-test-existence", ancestors(append(reads, writes...))...)
	rule("allow file-read* file-test-existence", append(subpaths(append(reads, writes...)), literal(sb.copy.certificates()))...)

	// The writable dirs themselves cannot be removed, replaced or locked.
	// Without file-link a file cannot get a second name: a link in the copy to
	// a file outside would make that file readable.
	rule("allow file-write*", subpaths(writes)...)
	rule("deny file-write-unlink file-write-flags", literals(writes)...)

	// Network: the proxy, and the sockets a command makes for itself.
	if proxyPort != "" {
		rule("allow network-outbound", fmt.Sprintf("(remote ip %q)", "localhost:"+proxyPort))
	}
	rule("allow network-bind network-inbound network-outbound", subpaths(writes)...)
	if sb.Localhost {
		rule("allow network-bind network-inbound", `(local ip "localhost:*")`)
		rule("allow network-outbound", `(remote ip "localhost:*")`)
	}

	return p.String()
}

// systemServices is what programs need from the system besides files: facts
// about the machine, the user database, /dev and terminals of their own. Not
// here, and so denied: the terminal optine runs in, the keychain and the
// certificate service (which fetches URLs on its own), the pasteboard, Apple
// events, starting apps or launchd jobs, and reading another process's
// arguments and environment.
const systemServices = `(allow sysctl-read
  (sysctl-name-prefix "hw.")
  (sysctl-name-prefix "machdep.cpu.")
  (sysctl-name "kern.argmax" "kern.boottime" "kern.hostname" "kern.maxfiles" "kern.maxfilesperproc"
    "kern.maxproc" "kern.maxprocperuid" "kern.ngroups" "kern.osproductversion" "kern.osrelease" "kern.ostype"
    "kern.osvariant_status" "kern.osversion" "kern.secure_kernel" "kern.usrstack64" "kern.version"
    "kern.sysv.semmns" "sysctl.proc_cputype" "vm.loadavg")
  (sysctl-name-prefix "net.routetable."))
(allow sysctl-write (sysctl-name "kern.grade_cputype"))
(allow mach-lookup
  (global-name "com.apple.system.opendirectoryd.libinfo")
  (global-name "com.apple.system.opendirectoryd.membership"))
(allow ipc-posix-sem)
(allow file-read* file-test-existence (literal "/dev/random") (literal "/dev/urandom"))
(allow file-read* file-test-existence file-write-data (literal "/dev/null") (literal "/dev/zero"))
(allow file-read* file-test-existence file-write-data (subpath "/dev/fd"))
(allow file-read* file-test-existence file-write-data file-ioctl (literal "/dev/dtracehelper"))
(allow pseudo-tty)
(allow file-read* file-test-existence file-write* file-ioctl (literal "/dev/ptmx"))
(allow file-read* file-test-existence file-write* file-ioctl
  (require-all (regex #"^/dev/ttys[0-9]+$") (extension "com.apple.sandbox.pty")))
`

func subpath(p string) string { return "(subpath " + quote(p) + ")" }
func literal(p string) string { return "(literal " + quote(p) + ")" }

func subpaths(paths []string) []string {
	out := make([]string, len(paths))
	for i, p := range paths {
		out[i] = subpath(p)
	}

	return out
}

func literals(paths []string) []string {
	out := make([]string, len(paths))
	for i, p := range paths {
		out[i] = literal(p)
	}

	return out
}

// ancestors names every directory above paths.
func ancestors(paths []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, p := range paths {
		for d := filepath.Dir(p); !seen[d]; d = filepath.Dir(d) {
			seen[d] = true
			out = append(out, literal(d))
		}
	}

	return out
}

// quote writes p as an SBPL string.
func quote(p string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(p) + `"`
}

// developerTools is where Apple's compilers and git are and which SDK they
// build for, found once. In /usr/bin there are only stand-ins that look the
// real ones up in a cache outside the sandbox, and would complain and take
// seconds for every call.
var developerTools = sync.OnceValues(func() (bins []string, sdk string) {
	output := func(argv ...string) string {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		out, _ := exec.CommandContext(ctx, argv[0], argv[1:]...).Output()

		return strings.TrimSpace(string(out))
	}

	dir := output("/usr/bin/xcode-select", "-p")
	if dir == "" {
		return nil, "" // not installed; asking xcrun would open the installer
	}
	for _, bin := range []string{dir + "/Toolchains/XcodeDefault.xctoolchain/usr/bin", dir + "/usr/bin"} {
		if fi, err := os.Stat(bin); err == nil && fi.IsDir() {
			bins = append(bins, bin)
		}
	}

	return bins, output("/usr/bin/xcrun", "--sdk", "macosx", "--show-sdk-path")
})

// searchPath is path without the directories the sandbox cannot read, and with
// bins in front of /usr/bin. Unlike a missing directory, a forbidden one ends
// some programs' search with an error.
func (sb *Sandbox) searchPath(path string, bins []string) string {
	var out []string
	for _, dir := range filepath.SplitList(path) {
		if dir == "/usr/bin" {
			out = append(out, bins...)
		}
		if real, err := platform.EvalSymlinks(dir); err == nil && sb.readable(real) {
			out = append(out, dir)
		}
	}

	return strings.Join(out, string(filepath.ListSeparator))
}

// systemRoots are the certificate authorities macOS trusts, as PEM. The
// service that checks certificates is out of the sandbox's reach, so tools
// verify against a file themselves. The one macOS ships, /etc/ssl/cert.pem,
// has fewer.
var systemRoots = sync.OnceValue(func() []byte {
	out, err := exec.Command("/usr/bin/security", "find-certificate", "-a", "-p", "/System/Library/Keychains/SystemRootCertificates.keychain").Output()
	if err != nil || len(out) == 0 {
		out, _ = os.ReadFile("/etc/ssl/cert.pem")
	}

	return out
})

func (m *mirror) certificates() string { return filepath.Join(m.run, "ca.pem") }

// env is CleanEnv with the sandbox's own home and temp dir, the proxy, and
// every tool cache under the sandbox's cache dir.
func (sb *Sandbox) env(proxy string) []string {
	var env []string
	bins, sdk := developerTools()
	for _, kv := range harnessPermissions.CleanEnv() {
		switch name, value, _ := strings.Cut(kv, "="); name {
		case "HOME", "TMPDIR":
		case "PATH":
			env = append(env, "PATH="+sb.searchPath(value, bins))
		default:
			env = append(env, kv)
		}
	}
	if sdk != "" {
		env = append(env, "SDKROOT="+sdk)
	}
	env = append(env, "HOME="+sb.copy.home(), "TMPDIR="+sb.copy.tmp())
	if proxy != "" {
		env = append(env, harnessProxy.Env(proxy)...)
	}
	env = append(env, cacheEnv(sb.Cache)...)
	env = append(env, sb.toolchainEnv()...)
	env = append(env, gitEnv()...)

	return append(env, certificateEnv(sb.copy.certificates())...)
}
