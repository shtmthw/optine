package harnessSandbox

import (
	"context"
	"os"
	"time"

	"github.com/shtmthw/optine/internal/harnessPermissions"
)

// testInCopy makes the tests run their commands in a mirror, as macOS and
// Windows do, so the mirror can be worked on without either. The commands
// still run under bubblewrap, with no network and only the copy writable.
var testInCopy = os.Getenv("OPTINE_TEST_COPY") != ""

func execute(sb *Sandbox, command string, timeout time.Duration) (string, int) {
	if !testInCopy {
		return sb.Exec(context.Background(), command, timeout)
	}

	sb.mu.Lock()
	defer sb.mu.Unlock()

	return sb.runInCopy(context.Background(), command, func(command string) (string, int) {
		argv := []string{sb.Tool, "--unshare-all", "--die-with-parent", "--new-session", "--proc", "/proc", "--dev", "/dev", "--tmpfs", "/tmp"}
		argv = append(argv, systemMounts()...)
		argv = append(argv, "--bind", sb.copy.run, sb.copy.run, "--remount-ro", "/", "--chdir", sb.copy.tree, "bash", "-c", command)
		env := []string{"PATH=/usr/bin:/bin", "HOME=" + sb.copy.home(), "TMPDIR=" + sb.copy.tmp()}

		return harnessPermissions.ExecContext(context.Background(), argv, sb.copy.tree, env, timeout)
	})
}
