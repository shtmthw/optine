package harnessSandbox

import (
	"encoding/binary"
	"fmt"
	"os"
	"runtime"
)

// The seccomp filter every sandboxed process runs under, bubblewrap's
// children and the network relay included. It is a second layer behind the
// namespaces: system calls a build or test run does not need, which reach
// into other processes or widely attacked kernel code, are refused.
//
//   - ptrace, process_vm_readv, process_vm_writev and pidfd_getfd, which read
//     or control another process, fail with EPERM.
//   - io_uring fails with ENOSYS, as on a kernel without it, so programs fall
//     back to ordinary I/O.
//   - socket() takes unix, IPv4 and IPv6, and netlink only for routing
//     (getaddrinfo lists interfaces with it). Every other family fails with
//     EAFNOSUPPORT. IP has to stay: tools reach the relay on 127.0.0.1, and
//     the network namespace has no other interface. The network namespace
//     does not cover every family: vsock reaches the hypervisor from inside.
//   - A call made through another architecture's ABI has other numbers and
//     would pass all of this unseen, so it kills the process. That includes
//     32-bit programs. amd64's x32 ABI fails with ENOSYS.

// seccompArch is one architecture's audit ID and system call numbers.
type seccompArch struct {
	audit    uint32
	x32      bool // amd64: the x32 ABI shares the audit ID, with bit 30 set
	inspect  []uint32
	ioUring  []uint32
	socketNr uint32
}

var seccompArches = map[string]seccompArch{
	"amd64": {audit: 0xC000003E, x32: true, inspect: []uint32{101, 310, 311, 438}, ioUring: []uint32{425, 426, 427}, socketNr: 41},
	"arm64": {audit: 0xC00000B7, inspect: []uint32{117, 270, 271, 438}, ioUring: []uint32{425, 426, 427}, socketNr: 198},
}

// Offsets into struct seccomp_data. The arguments are 64-bit; both
// architectures are little-endian, so the low half comes first, and the
// kernel reads socket's int arguments from the low half only.
const (
	seccompNr    = 0
	seccompAudit = 4
	seccompArg0  = 16
	seccompArg2  = 32
)

const (
	bpfLoad   = 0x20 // BPF_LD | BPF_W | BPF_ABS
	bpfJumpEq = 0x15 // BPF_JMP | BPF_JEQ | BPF_K
	bpfJumpGe = 0x35 // BPF_JMP | BPF_JGE | BPF_K
	bpfReturn = 0x06 // BPF_RET | BPF_K

	seccompAllow = 0x7fff0000
	seccompKill  = 0x80000000 // the whole process
	seccompErrno = 0x00050000 // or'ed with the errno

	// Linux errno values, which the syscall package lacks elsewhere.
	errPERM        = 1
	errNOSYS       = 38
	errAFNOSUPPORT = 97

	x32Bit = 0x40000000
)

// Address families and the netlink protocol the filter lets through.
const (
	familyUnix    = 1
	familyInet    = 2
	familyInet6   = 10
	familyNetlink = 16
	netlinkRoute  = 0
)

// bpfInstruction is struct sock_filter.
type bpfInstruction struct {
	Code   uint16
	Jt, Jf uint8
	K      uint32
}

// seccompProgram builds the filter. Each check is a jump over the return that
// follows it, so there are no distances to keep in step.
func seccompProgram(arch seccompArch) []bpfInstruction {
	load := func(offset uint32) bpfInstruction { return bpfInstruction{Code: bpfLoad, K: offset} }
	ret := func(action uint32) bpfInstruction { return bpfInstruction{Code: bpfReturn, K: action} }
	// unless skips the next instruction when the loaded word is not k.
	unless := func(k uint32) bpfInstruction { return bpfInstruction{Code: bpfJumpEq, Jf: 1, K: k} }
	when := func(k uint32) bpfInstruction { return bpfInstruction{Code: bpfJumpEq, Jt: 1, K: k} }

	p := []bpfInstruction{load(seccompAudit), when(arch.audit), ret(seccompKill), load(seccompNr)}
	if arch.x32 {
		p = append(p, bpfInstruction{Code: bpfJumpGe, Jf: 1, K: x32Bit}, ret(seccompErrno|errNOSYS))
	}
	for _, nr := range arch.inspect {
		p = append(p, unless(nr), ret(seccompErrno|errPERM))
	}
	for _, nr := range arch.ioUring {
		p = append(p, unless(nr), ret(seccompErrno|errNOSYS))
	}

	p = append(p, when(arch.socketNr), ret(seccompAllow), load(seccompArg0))
	for _, family := range []uint32{familyUnix, familyInet, familyInet6} {
		p = append(p, unless(family), ret(seccompAllow))
	}

	return append(p,
		when(familyNetlink), ret(seccompErrno|errAFNOSUPPORT),
		load(seccompArg2), unless(netlinkRoute), ret(seccompAllow),
		ret(seccompErrno|errAFNOSUPPORT),
	)
}

// checkSeccomp reports whether the filter exists for this architecture.
// Secure Mode does not run without it.
func checkSeccomp() error {
	if _, ok := seccompArches[runtime.GOARCH]; !ok {
		return fmt.Errorf("secure mode is unavailable: its system call filter supports amd64 and arm64, this is %s", runtime.GOARCH)
	}

	return nil
}

// seccompFD is where bwrap finds the filter: the first file passed to
// ExecContext.
const seccompFD = "3"

// seccompFile returns a pipe holding the filter for one bwrap launch, which
// reads it to the end. The caller closes it.
func seccompFile() (*os.File, error) {
	if err := checkSeccomp(); err != nil {
		return nil, err
	}

	r, w, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	// The program is far smaller than a pipe's buffer, so this cannot block.
	err = binary.Write(w, binary.LittleEndian, seccompProgram(seccompArches[runtime.GOARCH]))
	if closeErr := w.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		r.Close()
		return nil, err
	}

	return r, nil
}
