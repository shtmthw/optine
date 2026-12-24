package main

import (
	"fmt"

	"golang.org/x/sys/unix"
)

// unlockPTY makes the other end of the pty fd usable and returns its path.
func unlockPTY(fd int) (string, error) {
	if err := unix.IoctlSetPointerInt(fd, unix.TIOCSPTLCK, 0); err != nil {
		return "", err
	}
	n, err := unix.IoctlGetInt(fd, unix.TIOCGPTN)

	return fmt.Sprintf("/dev/pts/%d", n), err
}
