package harnessSandbox

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// sandbox_check asks the kernel what the sandbox of another process allows.
// macOS has no header for it, but browsers have relied on it for over a
// decade. It is called the way golang.org/x/sys/unix calls libSystem.

//go:cgo_import_dynamic libc_sandbox_check sandbox_check "/usr/lib/libSystem.B.dylib"

//go:linkname syscall_syscall6 syscall.syscall6
func syscall_syscall6(fn, a1, a2, a3, a4, a5, a6 uintptr) (r1, r2 uintptr, err syscall.Errno)

var libc_sandbox_check_trampoline_addr uintptr

const (
	filterPath  = 1          // SANDBOX_FILTER_PATH
	noReport    = 0x40000000 // SANDBOX_CHECK_NO_REPORT: a denial here is no violation to log
	stopTimeout = 5 * time.Second
)

// inSandboxOf reports whether pid runs under the profile of the sandbox with
// the run dir of m. Every profile names its own run dir, so only one lets a
// process read the temp dir in there and not the lock file next to it: other
// profiles allow both or neither. A process cannot leave its sandbox, and
// whatever it starts is in it too.
func inSandboxOf(pid int, m *mirror) bool {
	denied := func(op, path string) bool {
		var opName, pathName *byte
		var filter uintptr
		if op != "" {
			opName, _ = syscall.BytePtrFromString(op)
			pathName, _ = syscall.BytePtrFromString(path)
			filter = filterPath | noReport
		}
		result, _, errno := syscall_syscall6(libc_sandbox_check_trampoline_addr, uintptr(pid),
			uintptr(unsafe.Pointer(opName)), filter, uintptr(unsafe.Pointer(pathName)), 0, 0)

		return errno == 0 && int32(result) != 0
	}

	// Without an operation the answer is whether there is a sandbox at all.
	const read = "file-read-data"
	return denied("", "") && !denied(read, m.tmp()) && denied(read, m.lock.Name())
}

// killSandboxed ends every process in the sandbox of m. They are all stopped
// first: a shell whose child is killed goes on with its next command before
// its own turn comes.
func killSandboxed(m *mirror) error {
	const stopped, zombie = 4, 5
	_ = signalSandboxed(m, syscall.SIGSTOP, stopped, zombie)

	return signalSandboxed(m, syscall.SIGKILL, zombie)
}

// signalSandboxed sends sig to the processes in the sandbox of m that are in
// none of the states in done. It repeats until there are no more, since a
// process can start another one in the meantime.
func signalSandboxed(m *mirror, sig syscall.Signal, done ...int8) error {
	for deadline := time.Now().Add(stopTimeout); ; time.Sleep(5 * time.Millisecond) {
		procs, err := unix.SysctlKinfoProcSlice("kern.proc.uid", os.Getuid())
		if err != nil {
			return err
		}

		left := 0
		for _, p := range procs {
			pid := int(p.Proc.P_pid)
			if pid <= 1 || pid == os.Getpid() || slices.Contains(done, p.Proc.P_stat) || !inSandboxOf(pid, m) {
				continue
			}
			left++
			if err := syscall.Kill(pid, sig); err != nil && !errors.Is(err, syscall.ESRCH) {
				return fmt.Errorf("process %d: %w", pid, err)
			}
		}
		if left == 0 {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%d still running", left)
		}
	}
}
