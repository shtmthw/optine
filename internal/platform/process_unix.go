//go:build unix

package platform

import (
	"os/exec"
	"syscall"
)

// StartTree starts cmd so that kill, which is also what cancelling cmd's
// context does, ends every process cmd started: here, its process group.
// Call release after cmd.Wait.
func StartTree(cmd *exec.Cmd) (kill func() error, release func(), err error) {
	kill = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }

	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = kill

	return kill, func() {}, cmd.Start()
}
