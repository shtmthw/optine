package harnessSandbox

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Only a process of the sandbox account can start another one with a token of
// that account, so optine starts itself as the account first. This launcher
// starts the command with a weaker token than its own and ends before the
// command runs: a command could take over any process that has the same
// account, and must not find one that can do more than itself.
const launcherArg = "__sandbox-launch"

// launched is the launcher's answer, on its standard error. Standard output
// is the command's.
type launched struct {
	PID   uint32 `json:"pid,omitempty"`
	Error string `json:"error,omitempty"`
}

// launcher starts argv in dir, suspended, for optine (user, a SID) to resume.
//
//	optine __sandbox-launch USER DIR LOCALHOST-GROUP KEEP-LOCALHOST -- COMMAND...
func launcher(args []string) int {
	var answer launched
	pid, err := launchRestricted(args)
	if err != nil {
		answer.Error = err.Error()
	}
	answer.PID = pid
	if json.NewEncoder(os.Stderr).Encode(answer) != nil || err != nil {
		return 1
	}

	return 0
}

func launchRestricted(args []string) (pid uint32, err error) {
	if len(args) < 6 || args[4] != "--" {
		return 0, errors.New("usage: " + launcherArg + " USER DIR LOCALHOST-GROUP KEEP-LOCALHOST -- COMMAND...")
	}
	user, dir, argv := args[0], args[1], args[5:]
	localhost, err := windows.StringToSid(args[2])
	if err != nil {
		return 0, err
	}

	self, err := currentUser()
	if err != nil {
		return 0, err
	}
	// optine runs one command of the account at a time, so whatever else
	// belongs to it has outlived its command somehow.
	if err := endProcessesOf(self); err != nil {
		return 0, err
	}

	var token windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_ALL_ACCESS, &token); err != nil {
		return 0, err
	}
	defer token.Close()

	// Write access needs a grant to the account itself, which only the
	// sandbox's own folders have, or to everyone, which the devices every
	// program uses have. A folder that all users of the computer may write is
	// out of reach, and so is a workspace in one.
	everyone, err := windows.CreateWellKnownSid(windows.WinWorldSid)
	if err != nil {
		return 0, err
	}
	restricting := []*windows.SID{self, everyone}
	disable := []*windows.SID{localhost}
	if args[3] == "true" {
		restricting, disable = append(restricting, localhost), nil
	}
	restricted, err := restrictToken(token, disable, restricting)
	if err != nil {
		return 0, err
	}
	defer restricted.Close()
	// Everything the user's programs make is of medium integrity, and closed
	// to writes from below whoever has access otherwise: also the memory that
	// Git Bash windows share, which everyone may write.
	if err := lowerIntegrity(restricted, windows.WinLowLabelSid); err != nil {
		return 0, fmt.Errorf("lowering the integrity: %w", err)
	}

	// What optine may do with the process: see it end, start and stop it.
	sd, err := windows.SecurityDescriptorFromString(fmt.Sprintf("D:P(A;;GA;;;%s)(A;;GA;;;SY)(A;;0x%x;;;%s)", self, uint32(processRights), user))
	if err != nil {
		return 0, err
	}
	attrs := syscall.SecurityAttributes{SecurityDescriptor: uintptr(unsafe.Pointer(sd))}
	attrs.Length = uint32(unsafe.Sizeof(attrs))

	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir, cmd.Env = dir, os.Environ()
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stdout
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Token:             syscall.Token(restricted),
		CreationFlags:     windows.CREATE_SUSPENDED | windows.CREATE_NO_WINDOW,
		ProcessAttributes: &attrs,
	}
	if err := cmd.Start(); err != nil {
		return 0, err
	}

	return uint32(cmd.Process.Pid), nil
}

// processRights is what optine needs of a command's process.
const processRights = windows.SYNCHRONIZE | windows.PROCESS_QUERY_LIMITED_INFORMATION | windows.PROCESS_SUSPEND_RESUME | windows.PROCESS_TERMINATE

// endProcessesOf ends every other process of the account sid.
func endProcessesOf(sid *windows.SID) error {
	for range 50 {
		left, err := endOnce(sid)
		if err != nil || left == 0 {
			return err
		}
	}

	return errors.New("processes of an earlier command keep coming back")
}

func endOnce(sid *windows.SID) (left int, err error) {
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return 0, err
	}
	defer windows.CloseHandle(snapshot)

	entry := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	for err = windows.Process32First(snapshot, &entry); err == nil; err = windows.Process32Next(snapshot, &entry) {
		if entry.ProcessID == uint32(os.Getpid()) || !ownedBy(entry.ProcessID, sid) {
			continue
		}
		h, err := windows.OpenProcess(windows.PROCESS_TERMINATE|windows.SYNCHRONIZE, false, entry.ProcessID)
		if err != nil {
			continue // gone by now
		}
		left++
		_ = windows.TerminateProcess(h, 1)
		_, _ = windows.WaitForSingleObject(h, 1000)
		_ = windows.CloseHandle(h)
	}

	return left, nil
}

func ownedBy(pid uint32, sid *windows.SID) bool {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h)
	var token windows.Token
	if err := windows.OpenProcessToken(h, windows.TOKEN_QUERY, &token); err != nil {
		return false
	}
	defer token.Close()
	user, err := token.GetTokenUser()

	return err == nil && user.User.Sid.Equals(sid)
}
