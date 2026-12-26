package harnessSandbox

// defaultReadOnly are toolchain dirs that commonly live in home: the ones of
// other systems, and where Windows installers put programs that are for one
// user only. Only the ones that exist are used. Credentials stay out:
// ~/.cargo itself holds credentials.toml, so only its bin dir is listed.
var defaultReadOnly = []string{
	"~/go/bin", "~/.cargo/bin", "~/.rustup", "~/.local/bin", "~/.bun/bin", "~/.deno/bin",
	"~/AppData/Local/Programs/Python", "~/AppData/Roaming/nvm", "~/scoop/apps", "~/scoop/shims",
}
