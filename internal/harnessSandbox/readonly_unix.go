//go:build !windows

package harnessSandbox

// defaultReadOnly are toolchain bin dirs that commonly live in home. Only the
// ones that exist are used. Credentials stay out: ~/.cargo itself holds
// credentials.toml, so only its bin dir is listed.
var defaultReadOnly = []string{
	"~/go/bin", "~/.cargo/bin", "~/.rustup", "~/.local/bin",
	"~/.nvm/versions", "~/.bun/bin", "~/.deno/bin",
}
