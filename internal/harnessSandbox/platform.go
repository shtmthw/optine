package harnessSandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/shtmthw/optine/internal/harnessPermissions"
)

// systemBwrap is tried before $PATH; a variable so tests can fake a missing
// or broken bubblewrap.
var systemBwrap = "/usr/bin/bwrap"

// Check reports whether Secure Mode can run here, and returns the bwrap
// binary and its version. It trusts no version number: after the static
// checks it launches a real sandbox with the overlay and checks that a write
// landed in the upper dir and not in the lower one.
func Check() (bwrap, version string, err error) {
	if runtime.GOOS != "linux" {
		return "", "", fmt.Errorf("secure mode is unavailable: it needs Linux (bubblewrap and overlayfs), this is %s", runtime.GOOS)
	}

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

	sb := &Sandbox{Bwrap: bwrap, Cache: filepath.Join(dir, "cache")}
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

// SandboxConfigName is <config dir>/sandbox.json, the user's list of extra
// read-only paths. It is created with the defaults on first use.
const SandboxConfigName = harnessPermissions.SandboxConfigName

// defaultReadOnly are toolchain bin dirs that commonly live in home. Only the
// ones that exist are mounted. Credentials stay out: ~/.cargo itself holds
// credentials.toml, so only its bin dir is listed.
var defaultReadOnly = []string{
	"~/go/bin", "~/.cargo/bin", "~/.rustup", "~/.local/bin",
	"~/.nvm/versions", "~/.bun/bin", "~/.deno/bin",
}

// neverMounted are home paths that hold credentials or optine's own state; a
// read-only entry equal to, inside or containing one is refused.
var neverMounted = []string{
	"~/.ssh", "~/.gnupg", "~/.aws", "~/.config", "~/.docker", "~/.kube",
	"~/.mozilla", "~/.password-store", "~/.local/share/keyrings", "~/.netrc",
	"~/.git-credentials", "~/.pki", "~/.cargo/credentials.toml", "~/.npmrc",
	"~/.pypirc", "~/.terraform.d", "~/.azure", "~/.gcloud", "~/.vault-token",
}

// readOnlyPaths loads the configured read-only paths, resolved, that exist
// and are not already inside the workspace. A configured path that could
// expose credentials is an error, so Secure Mode does not start.
func readOnlyPaths(root string) ([]string, error) {
	entries, err := loadReadOnlyConfig()
	if err != nil {
		return nil, err
	}

	home := homeDir()
	configDir := filepath.Dir(harnessPermissions.AuthPath)

	var forbidden []string
	for _, f := range neverMounted {
		forbidden = append(forbidden, expandHome(f, home))
	}
	forbidden = append(forbidden, configDir)
	if real, err := filepath.EvalSymlinks(configDir); err == nil {
		forbidden = append(forbidden, real)
	}

	var out []string
	for _, e := range entries {
		p := filepath.Clean(expandHome(e, home))
		if !filepath.IsAbs(p) {
			return nil, fmt.Errorf("secure mode: read-only path %q in %s must be absolute or start with ~/", e, SandboxConfigName)
		}
		real, err := filepath.EvalSymlinks(p)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("secure mode: read-only path %q: %w", e, err)
		}

		for _, cand := range []string{p, real} {
			if home != "" && harnessPermissions.InsideRoot(cand, home) {
				return nil, fmt.Errorf("secure mode: read-only path %q in %s would mount your whole home dir", e, SandboxConfigName)
			}
			if harnessPermissions.IsSensitive(cand) {
				return nil, fmt.Errorf("secure mode: read-only path %q in %s is a sensitive path", e, SandboxConfigName)
			}
			for _, f := range forbidden {
				if harnessPermissions.InsideRoot(f, cand) || harnessPermissions.InsideRoot(cand, f) {
					return nil, fmt.Errorf("secure mode: read-only path %q in %s overlaps %s, which may hold credentials or optine state", e, SandboxConfigName, f)
				}
			}
		}

		if harnessPermissions.InsideRoot(root, real) {
			continue // the workspace is mounted already
		}
		out = append(out, real)
	}

	return out, nil
}

// loadReadOnlyConfig reads sandbox.json, writing it with the defaults when
// it does not exist yet so the user can find and edit it.
func loadReadOnlyConfig() ([]string, error) {
	path := harnessPermissions.ConfigSubdir(SandboxConfigName)
	if path == "" {
		return nil, errors.New("secure mode: optine config dir unavailable")
	}

	var cfg struct {
		ReadOnly []string `json:"readOnly"`
	}

	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		cfg.ReadOnly = defaultReadOnly
		data, _ := json.MarshalIndent(cfg, "", "  ")
		if err := os.WriteFile(path, append(data, '\n'), 0o600); err != nil {
			return nil, fmt.Errorf("secure mode: writing %s: %w", path, err)
		}
		return defaultReadOnly, nil
	}
	if err != nil {
		return nil, fmt.Errorf("secure mode: reading %s: %w", path, err)
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("secure mode: %s is not valid JSON: %w", path, err)
	}

	return cfg.ReadOnly, nil
}

func expandHome(p, home string) string {
	if p == "~" {
		return home
	}
	if rest, ok := strings.CutPrefix(p, "~/"); ok {
		return filepath.Join(home, rest)
	}

	return p
}

// removeTree removes dir even where overlayfs left a work dir with mode 000.
func removeTree(dir string) error {
	_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			_ = os.Chmod(path, 0o700)
		}
		return nil
	})

	return os.RemoveAll(dir)
}
