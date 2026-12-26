package harnessSandbox

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/shtmthw/optine/internal/harnessPermissions"
	"github.com/shtmthw/optine/internal/platform"
)

// SandboxConfigName is <config dir>/sandbox.json, the user's settings for the
// sandbox, see config. It is created with the defaults on first use.
const SandboxConfigName = harnessPermissions.SandboxConfigName

// neverMounted are home paths that hold credentials or optine's own state; a
// read-only entry equal to, inside or containing one is refused.
var neverMounted = []string{
	"~/.ssh", "~/.gnupg", "~/.aws", "~/.config", "~/.docker", "~/.kube",
	"~/.mozilla", "~/.password-store", "~/.local/share/keyrings", "~/.netrc",
	"~/.git-credentials", "~/.pki", "~/.cargo/credentials.toml", "~/.npmrc",
	"~/.pypirc", "~/.terraform.d", "~/.azure", "~/.gcloud", "~/.vault-token",

	"~/Library/Keychains", "~/Library/Application Support", "~/Library/Cookies",

	"~/AppData/Roaming/Microsoft", "~/AppData/Roaming/Mozilla", "~/AppData/Roaming/gnupg",
	"~/AppData/Roaming/GitHub CLI", "~/AppData/Roaming/gcloud", "~/AppData/Roaming/NuGet",
	"~/AppData/Local/Microsoft/Credentials", "~/AppData/Local/Microsoft/Edge", "~/AppData/Local/Google",
}

// readOnlyPaths returns the configured read-only paths, resolved, that exist
// and are not already inside the workspace. A configured path that could
// expose credentials is an error, so Secure Mode does not start.
func readOnlyPaths(entries []string, root string) ([]string, error) {
	home := homeDir()
	configDir := filepath.Dir(harnessPermissions.AuthPath)

	var forbidden []string
	for _, f := range neverMounted {
		forbidden = append(forbidden, expandHome(f, home))
	}
	forbidden = append(forbidden, configDir)
	if real, err := platform.EvalSymlinks(configDir); err == nil {
		forbidden = append(forbidden, real)
	}

	var out []string
	for _, e := range entries {
		p := filepath.Clean(expandHome(e, home))
		if !filepath.IsAbs(p) {
			return nil, fmt.Errorf("secure mode: read-only path %q in %s must be absolute or start with ~/", e, SandboxConfigName)
		}
		real, err := platform.EvalSymlinks(p)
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

// config is sandbox.json.
type config struct {
	ReadOnly []string `json:"readOnly"`
	// Localhost lets commands use this machine's own ports. macOS and Windows
	// have no network of the sandbox's own, so it also lets them reach every
	// service that listens on this machine. Linux ignores it.
	Localhost bool `json:"localhost,omitempty"`
}

// loadConfig reads sandbox.json, writing it with the defaults when it does
// not exist yet so the user can find and edit it.
func loadConfig() (config, error) {
	var cfg config
	path := harnessPermissions.ConfigSubdir(SandboxConfigName)
	if path == "" {
		return cfg, errors.New("secure mode: optine config dir unavailable")
	}

	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		cfg.ReadOnly = defaultReadOnly
		data, _ := json.MarshalIndent(cfg, "", "  ")
		if err := os.WriteFile(path, append(data, '\n'), 0o600); err != nil {
			return cfg, fmt.Errorf("secure mode: writing %s: %w", path, err)
		}
		return cfg, nil
	}
	if err != nil {
		return cfg, fmt.Errorf("secure mode: reading %s: %w", path, err)
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return cfg, fmt.Errorf("secure mode: %s is not valid JSON: %w", path, err)
	}

	return cfg, nil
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
