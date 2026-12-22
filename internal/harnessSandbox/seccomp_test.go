package harnessSandbox

import (
	"fmt"
	"runtime"
	"strings"
	"syscall"
	"testing"
)

// verdict runs the filter on one system call, as the kernel would.
func verdict(t *testing.T, program []bpfInstruction, audit, nr uint32, args ...uint32) uint32 {
	t.Helper()

	data := map[uint32]uint32{seccompNr: nr, seccompAudit: audit}
	for i, arg := range args {
		data[uint32(seccompArg0+8*i)] = arg
	}

	var word uint32
	for pc := 0; pc < len(program); pc++ {
		in := program[pc]
		jump := func(taken bool) {
			if taken {
				pc += int(in.Jt)
			} else {
				pc += int(in.Jf)
			}
		}

		switch in.Code {
		case bpfLoad:
			word = data[in.K]
		case bpfJumpEq:
			jump(word == in.K)
		case bpfJumpGe:
			jump(word >= in.K)
		case bpfReturn:
			return in.K
		default:
			t.Fatalf("unknown instruction %#x", in.Code)
		}
	}
	t.Fatal("the filter ends without a verdict")

	return 0
}

// Both architectures' filters, including the one this machine cannot run.
func TestSeccompProgram(t *testing.T) {
	const (
		eperm = seccompErrno | errPERM
		nosys = seccompErrno | errNOSYS
		noFam = seccompErrno | errAFNOSUPPORT
	)

	for name, arch := range seccompArches {
		t.Run(name, func(t *testing.T) {
			program := seccompProgram(arch)

			for _, nr := range arch.inspect {
				if got := verdict(t, program, arch.audit, nr); got != eperm {
					t.Errorf("call %d = %#x, want EPERM", nr, got)
				}
			}
			for _, nr := range arch.ioUring {
				if got := verdict(t, program, arch.audit, nr); got != nosys {
					t.Errorf("call %d = %#x, want ENOSYS", nr, got)
				}
			}
			for _, nr := range []uint32{0, 1, arch.socketNr - 1, arch.socketNr + 1, 424, 428, 439} {
				if got := verdict(t, program, arch.audit, nr); got != seccompAllow {
					t.Errorf("call %d = %#x, want it allowed", nr, got)
				}
			}

			for family := range uint32(64) {
				want := uint32(noFam)
				if family == familyUnix || family == familyInet || family == familyInet6 {
					want = seccompAllow
				}
				if got := verdict(t, program, arch.audit, arch.socketNr, family, 1, 6); got != want {
					t.Errorf("socket family %d = %#x, want %#x", family, got, want)
				}
			}
			if got := verdict(t, program, arch.audit, arch.socketNr, familyNetlink, 3, netlinkRoute); got != seccompAllow {
				t.Errorf("a netlink route socket = %#x, want it allowed", got)
			}

			if got := verdict(t, program, 0x40000003, 1); got != seccompKill {
				t.Errorf("an i386 call = %#x, want the process killed", got)
			}
			if arch.x32 {
				if got := verdict(t, program, arch.audit, x32Bit|arch.inspect[0]); got != nosys {
					t.Errorf("an x32 call = %#x, want ENOSYS", got)
				}
			}
		})
	}
}

// trySyscallsArg makes the test binary, which is mounted in the sandbox as
// the relay, make the filtered calls itself and print what each returned.
const trySyscallsArg = "__try-syscalls"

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

func TestSecureFiltersSystemCalls(t *testing.T) {
	sb, _ := newSandbox(t, nil)

	out, code := run(t, sb, relayBin+" "+trySyscallsArg)
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	for name, want := range map[string]int{
		"ptrace": errPERM, "readv": errPERM, "writev": errPERM, "getfd": errPERM,
		"uring_setup": errNOSYS, "uring_enter": errNOSYS, "uring_register": errNOSYS,
		"unix": 0, "inet": 0, "inet6": 0, "route": 0,
		"audit": errAFNOSUPPORT, "packet": errAFNOSUPPORT, "alg": errAFNOSUPPORT, "vsock": errAFNOSUPPORT,
	} {
		if line := fmt.Sprintf("%s=%d\n", name, want); !strings.Contains(out, line) {
			t.Errorf("want %q in:\n%s", strings.TrimSpace(line), out)
		}
	}

	// Mode 2 is a filter; the shell and everything it starts inherit it.
	if out, _ := run(t, sb, "cat /proc/self/status"); !strings.Contains(out, "Seccomp:\t2") {
		t.Fatalf("the command runs without a filter:\n%s", out)
	}
}

func TestSeccompFile(t *testing.T) {
	if err := checkSeccomp(); err != nil {
		t.Skip(err)
	}
	f, err := seccompFile()
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	buf := make([]byte, 64*1024)
	n, _ := f.Read(buf)
	if want := 8 * len(seccompProgram(seccompArches[runtime.GOARCH])); n != want {
		t.Fatalf("the filter is %d bytes, want %d", n, want)
	}
}
