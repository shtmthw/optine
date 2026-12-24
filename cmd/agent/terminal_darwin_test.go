package main

import (
	"unsafe"

	"golang.org/x/sys/unix"
)

// unlockPTY makes the other end of the pty fd usable and returns its path.
func unlockPTY(fd int) (string, error) {
	var name [128]byte // the size TIOCPTYGNAME is defined with
	for _, req := range []uint{unix.TIOCPTYGRANT, unix.TIOCPTYUNLK, unix.TIOCPTYGNAME} {
		if _, _, errno := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), uintptr(req), uintptr(unsafe.Pointer(&name[0]))); errno != 0 {
			return "", errno
		}
	}

	return unix.ByteSliceToString(name[:]), nil
}
