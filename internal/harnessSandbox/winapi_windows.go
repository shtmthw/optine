package harnessSandbox

import (
	"fmt"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Windows functions that golang.org/x/sys/windows does not have.

var (
	advapi32 = windows.NewLazySystemDLL("advapi32.dll")
	netapi32 = windows.NewLazySystemDLL("netapi32.dll")
	ntdll    = windows.NewLazySystemDLL("ntdll.dll")
	shell32  = windows.NewLazySystemDLL("shell32.dll")
	user32   = windows.NewLazySystemDLL("user32.dll")

	procCreateProcessWithLogon = advapi32.NewProc("CreateProcessWithLogonW")
	procCreateRestrictedToken  = advapi32.NewProc("CreateRestrictedToken")
	procLocalGroupAdd          = netapi32.NewProc("NetLocalGroupAdd")
	procLocalGroupAddMembers   = netapi32.NewProc("NetLocalGroupAddMembers")
	procLocalGroupDel          = netapi32.NewProc("NetLocalGroupDel")
	procUserAdd                = netapi32.NewProc("NetUserAdd")
	procUserDel                = netapi32.NewProc("NetUserDel")
	procUserSetInfo            = netapi32.NewProc("NetUserSetInfo")
	procCreateDirectoryObject  = ntdll.NewProc("NtCreateDirectoryObject")
	procResumeProcess          = ntdll.NewProc("NtResumeProcess")
	procUpcaseUnicodeChar      = ntdll.NewProc("RtlUpcaseUnicodeChar")
	procShellExecuteEx         = shell32.NewProc("ShellExecuteExW")
	procCreateDesktop          = user32.NewProc("CreateDesktopW")
	procProcessWindowStation   = user32.NewProc("GetProcessWindowStation")
	procUserObjectInformation  = user32.NewProc("GetUserObjectInformationW")
)

func utf16Ptr(s string) *uint16 {
	p, err := windows.UTF16PtrFromString(s)
	if err != nil { // a zero byte inside, which nothing here has
		return new(uint16)
	}

	return p
}

// createProcessWithLogon starts commandLine as the local account user, in its
// own logon session and without loading a profile for it.
func createProcessWithLogon(user, password, exe, commandLine, dir string, env []uint16, flags uint32, si *windows.StartupInfo) (windows.ProcessInformation, error) {
	var pi windows.ProcessInformation
	line, err := windows.UTF16FromString(commandLine) // Windows writes to it
	if err != nil {
		return pi, err
	}
	ok, _, errno := procCreateProcessWithLogon.Call(
		uintptr(unsafe.Pointer(utf16Ptr(user))),
		uintptr(unsafe.Pointer(utf16Ptr("."))),
		uintptr(unsafe.Pointer(utf16Ptr(password))),
		0,
		uintptr(unsafe.Pointer(utf16Ptr(exe))),
		uintptr(unsafe.Pointer(&line[0])),
		uintptr(flags|windows.CREATE_UNICODE_ENVIRONMENT),
		uintptr(unsafe.Pointer(&env[0])),
		uintptr(unsafe.Pointer(utf16Ptr(dir))),
		uintptr(unsafe.Pointer(si)),
		uintptr(unsafe.Pointer(&pi)))
	if ok == 0 {
		return pi, fmt.Errorf("starting a process as %s: %w", user, errno)
	}

	return pi, nil
}

const (
	disableMaxPrivilege = 0x1
	writeRestricted     = 0x8
)

// restrictToken returns token without privileges, with the groups in disable
// only good for denying, and with write access only where Windows would give
// it to one of the restricting SIDs as well.
func restrictToken(token windows.Token, disable, restricting []*windows.SID) (windows.Token, error) {
	return restrictTokenWith(disableMaxPrivilege|writeRestricted, token, disable, restricting)
}

func restrictTokenWith(flags uintptr, token windows.Token, disable, restricting []*windows.SID) (windows.Token, error) {
	attrs := func(sids []*windows.SID) (count, list uintptr, keep []windows.SIDAndAttributes) {
		for _, sid := range sids {
			keep = append(keep, windows.SIDAndAttributes{Sid: sid})
		}
		if len(keep) == 0 {
			return 0, 0, nil
		}
		return uintptr(len(keep)), uintptr(unsafe.Pointer(&keep[0])), keep
	}
	nDisable, pDisable, keep1 := attrs(disable)
	nRestrict, pRestrict, keep2 := attrs(restricting)

	var restricted windows.Token
	ok, _, errno := procCreateRestrictedToken.Call(uintptr(token), flags,
		nDisable, pDisable, 0, 0, nRestrict, pRestrict, uintptr(unsafe.Pointer(&restricted)))
	_, _ = keep1, keep2
	if ok == 0 {
		return 0, fmt.Errorf("restricting the token: %w", errno)
	}

	return restricted, nil
}

// lowerIntegrity gives token an integrity level below its own.
func lowerIntegrity(token windows.Token, level windows.WELL_KNOWN_SID_TYPE) error {
	sid, err := windows.CreateWellKnownSid(level)
	if err != nil {
		return err
	}
	label := windows.Tokenmandatorylabel{Label: windows.SIDAndAttributes{Sid: sid, Attributes: windows.SE_GROUP_INTEGRITY}}

	return windows.SetTokenInformation(token, windows.TokenIntegrityLevel, (*byte)(unsafe.Pointer(&label)), label.Size())
}

// resumeProcess starts a process that was created suspended.
func resumeProcess(process windows.Handle) error {
	if status, _, _ := procResumeProcess.Call(uintptr(process)); uint32(status) != 0 {
		return windows.NTStatus(uint32(status))
	}

	return nil
}

// netStatus is the result of a Net* function: 0 or an error code.
func netStatus(proc *windows.LazyProc, args ...uintptr) syscall.Errno {
	status, _, _ := proc.Call(args...)

	return syscall.Errno(uint32(status))
}

// envBlock encodes env the way CreateProcess takes it. Of two names that
// differ only in case the last one wins, as Windows has just one.
func envBlock(env []string) ([]uint16, error) {
	var out []uint16
	for _, kv := range dedupEnv(env) {
		enc, err := windows.UTF16FromString(kv)
		if err != nil {
			return nil, fmt.Errorf("environment: %w", err)
		}
		out = append(out, enc...)
	}

	return append(out, 0, 0), nil
}
