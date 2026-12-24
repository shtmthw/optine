package harnessSandbox

import (
	"fmt"
	"runtime"
	"syscall"
)

func trySyscalls() {
	arch := seccompArches[runtime.GOARCH]

	call := func(name string, nr uint32, args ...uintptr) {
		args = append(args, make([]uintptr, 6)...)
		fd, _, errno := syscall.Syscall6(uintptr(nr), args[0], args[1], args[2], args[3], args[4], args[5])
		if errno == 0 && nr == arch.socketNr {
			syscall.Close(int(fd))
		}
		fmt.Printf("%s=%d\n", name, errno)
	}

	// PTRACE_TRACEME is allowed anywhere without a filter; the others are
	// refused here even with arguments that are wrong for them.
	for i, name := range []string{"ptrace", "readv", "writev", "getfd"} {
		call(name, arch.inspect[i])
	}
	for i, name := range []string{"uring_setup", "uring_enter", "uring_register"} {
		call(name, arch.ioUring[i])
	}
	call("unix", arch.socketNr, familyUnix, 1)
	call("inet", arch.socketNr, familyInet, 1)
	call("inet6", arch.socketNr, familyInet6, 1)
	call("route", arch.socketNr, familyNetlink, 3, netlinkRoute)
	call("audit", arch.socketNr, familyNetlink, 3, 9)
	call("packet", arch.socketNr, 17, 3)
	call("alg", arch.socketNr, 38, 5)
	call("vsock", arch.socketNr, 40, 1)
}
