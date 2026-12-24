//go:build unix

package main

import (
	"errors"
	"os"
	"os/exec"
	"syscall"

	"golang.org/x/sys/unix"
)

// startInTerminal starts bin in dir on a new pty.
func startInTerminal(bin, dir string, env []string) (*terminal, error) {
	pty, err := os.OpenFile("/dev/ptmx", os.O_RDWR, 0)
	if err != nil {
		return nil, err
	}
	name, err := unlockPTY(int(pty.Fd()))
	if err != nil {
		return nil, err
	}
	tty, err := os.OpenFile(name, os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		return nil, err
	}
	defer tty.Close()
	// Only now: on macOS the pty has no size to set until this end is open.
	resize := func(cols, rows int) error {
		return unix.IoctlSetWinsize(int(pty.Fd()), unix.TIOCSWINSZ, &unix.Winsize{Col: uint16(cols), Row: uint16(rows)})
	}
	if err := resize(cols, rows); err != nil {
		return nil, err
	}

	cmd := exec.Command(bin)
	cmd.Dir, cmd.Env = dir, env
	cmd.Stdin, cmd.Stdout, cmd.Stderr = tty, tty, tty
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true}
	if err := cmd.Start(); err != nil {
		return nil, err
	}

	return &terminal{
		in:     pty,
		out:    pty,
		resize: resize,
		wait: func() (int, error) {
			err := cmd.Wait()
			var exit *exec.ExitError
			if errors.As(err, &exit) {
				return exit.ExitCode(), nil
			}
			return 0, err
		},
		kill: func() {
			_ = cmd.Process.Kill()
			_ = pty.Close()
		},
	}, nil
}
