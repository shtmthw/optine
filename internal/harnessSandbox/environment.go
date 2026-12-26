//go:build darwin || windows

package harnessSandbox

import (
	"fmt"
	"path/filepath"
	"slices"
)

// What macOS and Windows tell a command about its surroundings, beyond what
// Linux needs to: there the sandbox is at the workspace's own path, with a
// home and a network of its own.

// gitEnv configures git for a copy of the workspace. The copy's files have
// other inode numbers and change times than the ones in git's index, which
// would make git read every file again and rewrite the index each time, and
// they can belong to another user. The credential helpers need what the
// sandbox does not have.
func gitEnv(more ...string) []string {
	settings := append([]string{
		"core.checkStat", "minimal",
		"core.trustctime", "false",
		"safe.directory", "*",
		"credential.helper", "",
	}, more...)

	env := []string{fmt.Sprintf("GIT_CONFIG_COUNT=%d", len(settings)/2)}
	for i := 0; i < len(settings); i += 2 {
		env = append(env,
			fmt.Sprintf("GIT_CONFIG_KEY_%d=%s", i/2, settings[i]),
			fmt.Sprintf("GIT_CONFIG_VALUE_%d=%s", i/2, settings[i+1]))
	}

	return env
}

// certificateEnv has tools verify HTTPS against the PEM file bundle.
func certificateEnv(bundle string) []string {
	return []string{
		"SSL_CERT_FILE=" + bundle,
		"CURL_CA_BUNDLE=" + bundle,
		"REQUESTS_CA_BUNDLE=" + bundle,
		"PIP_CERT=" + bundle,
		"CARGO_HTTP_CAINFO=" + bundle,
		"GIT_SSL_CAINFO=" + bundle,
	}
}

// toolchainEnv points tools that look for their toolchains in home at the
// real one, where the read-only paths let the sandbox read them. Only for
// sandboxes whose home is another directory.
func (sb *Sandbox) toolchainEnv() []string {
	rustup := filepath.Join(homeDir(), ".rustup")
	if slices.Contains(sb.ReadOnly, rustup) {
		return []string{"RUSTUP_HOME=" + rustup}
	}

	return nil
}

// localhostNote tells the model whether commands may use this machine's own
// ports, where the sandbox has no network of its own.
func (sb *Sandbox) localhostNote() string {
	if sb.Localhost {
		return ""
	}

	return " Connections to localhost are blocked too, also between a server and a client that one command starts, so tests that start a local server fail; the user can allow them with \"localhost\": true in " + SandboxConfigName + "."
}
