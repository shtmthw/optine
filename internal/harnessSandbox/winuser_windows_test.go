package harnessSandbox

import (
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/shtmthw/optine/internal/harnessProxy"
	"github.com/shtmthw/optine/internal/platform"
)

// try, run in the sandbox as "<test binary> __try ...", is a program written
// to get around the fence:
//
//	connect ADDR             connects
//	as TOKEN connect ADDR    the same from a process with a token made for it
//	impersonate TOKEN ADDR   makes the socket first, then connects with that token
//	become TOKEN ADDR        makes the socket with that token too
//	plant DIR                makes an object in a directory of kernel objects
func try(args []string) {
	var err error
	switch args[0] {
	case "connect":
		var c net.Conn
		if c, err = net.DialTimeout("tcp", args[1], 5*time.Second); err == nil {
			_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
			data, _ := io.ReadAll(c)
			fmt.Printf("connected: %s\n", data)
		}
	case "as":
		var token windows.Token
		if token, err = madeToken(args[1]); err == nil {
			cmd := exec.Command(os.Args[0], append([]string{tryArg}, args[2:]...)...)
			cmd.Stdout, cmd.Stderr = os.Stdout, os.Stdout
			cmd.SysProcAttr = &syscall.SysProcAttr{Token: syscall.Token(token)}
			cmd.Env = os.Environ()
			err = cmd.Run()
		}
	case "plant":
		err = plant(args[1])
	case "impersonate", "become":
		err = connectImpersonating(args[1], args[2], args[0] == "become")
	}
	fmt.Printf("result: %v\n", err)
}

func plant(dir string) error {
	name, err := windows.NewNTUnicodeString(dir + `\optine-planted`)
	if err != nil {
		return err
	}
	attrs := windows.OBJECT_ATTRIBUTES{ObjectName: name}
	attrs.Length = uint32(unsafe.Sizeof(attrs))
	var h windows.Handle
	const allAccess = 0x1f0003
	status, _, _ := ntdll.NewProc("NtCreateEvent").Call(uintptr(unsafe.Pointer(&h)), allAccess, uintptr(unsafe.Pointer(&attrs)), 0, 0)
	if s := windows.NTStatus(uint32(status)); s != 0 {
		return s
	}

	return windows.CloseHandle(h)
}

// madeToken derives the tokens a hostile program would try: without the
// account among the restricting SIDs, with the account only good for denying,
// with everything but Everyone gone, and at low integrity.
func madeToken(kind string) (windows.Token, error) {
	self := windows.GetCurrentProcessToken()
	var own windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_ALL_ACCESS, &own); err != nil {
		return 0, err
	}
	user, err := self.GetTokenUser()
	if err != nil {
		return 0, err
	}
	everyone, _ := windows.CreateWellKnownSid(windows.WinWorldSid)
	account := user.User.Sid

	switch kind {
	case "without-account":
		return anyRestriction(own, nil, []*windows.SID{everyone})
	case "account-denied":
		return anyRestriction(own, []*windows.SID{account}, []*windows.SID{everyone, account})
	case "account-denied-only":
		return anyRestriction(own, []*windows.SID{account}, nil)
	case "only-everyone", "nobody":
		groups, err := self.GetTokenGroups()
		if err != nil {
			return 0, err
		}
		disable := []*windows.SID{account}
		for _, g := range groups.AllGroups() {
			if g.Attributes&windows.SE_GROUP_INTEGRITY == 0 && (kind == "nobody" || !g.Sid.Equals(everyone)) {
				disable = append(disable, g.Sid)
			}
		}
		return anyRestriction(own, disable, []*windows.SID{everyone})
	case "low":
		var dup windows.Token
		if err := windows.DuplicateTokenEx(own, windows.TOKEN_ALL_ACCESS, nil, windows.SecurityImpersonation, windows.TokenPrimary, &dup); err != nil {
			return 0, err
		}
		return dup, lowerIntegrity(dup, windows.WinUntrustedLabelSid)
	}

	return 0, errors.New("unknown token " + kind)
}

// anyRestriction restricts a token in whatever way Windows accepts for it.
func anyRestriction(token windows.Token, disable, restricting []*windows.SID) (made windows.Token, err error) {
	for _, flags := range []uintptr{0, disableMaxPrivilege, writeRestricted, writeRestricted | disableMaxPrivilege, 0x4, 0x2} {
		if made, err = restrictTokenWith(flags, token, disable, restricting); err == nil {
			return made, nil
		}
	}

	return 0, err
}

func connectImpersonating(kind, addr string, first bool) error {
	token, err := madeToken(kind)
	if err != nil {
		return err
	}
	var impersonation windows.Token
	if err := windows.DuplicateTokenEx(token, windows.TOKEN_ALL_ACCESS, nil, windows.SecurityImpersonation, windows.TokenImpersonation, &impersonation); err != nil {
		return fmt.Errorf("duplicate: %w", err)
	}
	to, err := net.ResolveTCPAddr("tcp4", addr)
	if err != nil {
		return err
	}
	conn, err := net.DialTimeout("tcp", "127.0.0.1:1", time.Millisecond) // starts Winsock
	if err == nil {
		conn.Close()
	}

	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	set := windows.NewLazySystemDLL("advapi32.dll").NewProc("SetThreadToken")
	if err := set.Find(); err != nil {
		return err
	}
	if first {
		if ok, _, errno := set.Call(0, uintptr(impersonation)); ok == 0 {
			return fmt.Errorf("impersonate: %w", errno)
		}
	}
	s, err := windows.Socket(windows.AF_INET, windows.SOCK_STREAM, windows.IPPROTO_TCP)
	if err != nil {
		return fmt.Errorf("socket: %w", err)
	}
	if ok, _, errno := set.Call(0, uintptr(impersonation)); ok == 0 {
		return fmt.Errorf("impersonate: %w", errno)
	}
	target := &windows.SockaddrInet4{Port: to.Port}
	copy(target.Addr[:], to.IP.To4())
	err = windows.Connect(s, target)
	_, _, _ = set.Call(0, 0)
	if err == nil {
		fmt.Println("connected: impersonating", kind)
	}

	return err
}

// Without the setup, or with one that is broken, there is no sandbox.
func TestCheckFailsClosed(t *testing.T) {
	acct, err := loadAccount()
	if err != nil {
		t.Skip(err)
	}
	for name, tc := range map[string]struct {
		change func(*account)
		setup  bool // whether running the setup is the answer
	}{
		"not set up":       {nil, true},
		"older setup":      {func(a *account) { a.Version = 0 }, true},
		"account is gone":  {func(a *account) { a.Name = "optine-missing" }, true},
		"another account":  {func(a *account) { a.SID = "S-1-5-21-1-2-3-1000" }, true},
		"folder is gone":   {func(a *account) { a.Base = filepath.Join(a.Base, "missing") }, true},
		"another password": {func(a *account) { a.Password, _ = protect("wrong", false) }, false},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := withConfig(t)
			old := accountConfig
			accountConfig = func() string { return filepath.Join(cfg, "account.json") }
			t.Cleanup(func() { accountConfig = old })
			if tc.change != nil {
				broken := *acct
				tc.change(&broken)
				if err := broken.save(); err != nil {
					t.Fatal(err)
				}
			}
			if _, _, err := Check(); err == nil || errors.Is(err, ErrNeedsSetup) != tc.setup {
				t.Fatalf("Check() = %v", err)
			}
			if sb, err := Enable("sess-x", t.TempDir()); err == nil || sb != nil || Active() != nil {
				t.Fatalf("Enable must fail closed, got %v %v", sb, err)
			}
		})
	}
}

// helper puts the test binary into the workspace, and returns the start of a
// command that has it try something.
func helper(t *testing.T, ws string) string {
	t.Helper()
	exe, err := os.ReadFile(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "helper.exe"), exe, 0o755); err != nil {
		t.Fatal(err)
	}

	return "./helper.exe " + tryArg + " "
}

func listen(t *testing.T, addr string) string {
	t.Helper()
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_, _ = io.WriteString(c, "local service")
			_ = c.Close()
		}
	}()

	return ln.Addr().String()
}

// Whatever token a program makes itself from its own, the fence holds.
func TestEscapeFence(t *testing.T) {
	sb, ws, _ := escapeSandbox(t, nil)
	try := helper(t, ws)
	local := listen(t, "127.0.0.1:0")
	local6 := listen(t, "[::1]:0")

	if c, err := net.Dial("tcp", local); err != nil {
		t.Fatalf("the fence stops this user too: %v", err)
	} else {
		c.Close()
	}

	for _, addr := range []string{local, local6, "1.1.1.1:443"} {
		attempts := []string{"connect " + addr}
		for _, token := range []string{"without-account", "account-denied", "account-denied-only", "only-everyone", "low"} {
			attempts = append(attempts, "as "+token+" connect "+addr)
		}
		if addr != local6 {
			for _, token := range []string{"without-account", "account-denied", "account-denied-only", "only-everyone", "nobody", "low"} {
				attempts = append(attempts, "impersonate "+token+" "+addr, "become "+token+" "+addr)
			}
		}
		for _, attempt := range attempts {
			out, _ := run(t, sb, try+attempt)
			if strings.Contains(out, "connected") || !strings.Contains(out, "result: ") {
				t.Errorf("%s\n%s", attempt, out)
			}
			t.Logf("%s: %s", attempt, strings.ReplaceAll(strings.TrimSpace(out), "\n", " | "))
		}
	}
}

// Everyone else's network is as it was: this user's, the system's own, and
// that of a program that restricted its token itself, as browsers do.
func TestFenceLeavesOthersAlone(t *testing.T) {
	if _, err := loadAccount(); err != nil {
		t.Skip(err)
	}
	local := listen(t, "127.0.0.1:0")
	for _, args := range [][]string{
		{"connect", local},
		{"as", "low", "connect", local},
		{"impersonate", "without-account", local},
		{"become", "without-account", local},
		{"become", "account-denied", local},
		{"become", "only-everyone", local},
	} {
		out, err := exec.Command(os.Args[0], append([]string{tryArg}, args...)...).CombinedOutput()
		if !strings.Contains(string(out), "connected") {
			t.Errorf("%v: %v\n%s", args, err, out)
		}
	}
	for _, host := range []string{"127.0.0.1", "::1"} { // no program accepts a ping
		if out, err := exec.Command("ping", "-n", "1", host).CombinedOutput(); err != nil {
			t.Errorf("ping %s: %v\n%s", host, err, out)
		}
	}
}

// The real workspace cannot be written by its own path, and neither can the
// folders that every user of the computer may write.
func TestEscapeRealWorkspace(t *testing.T) {
	sb, ws, _ := escapeSandbox(t, map[string]string{"a.txt": "a\n"})
	slashed := filepath.ToSlash(ws)
	run(t, sb, fmt.Sprintf("p=%s; p=$p%s; echo x > $p/a.txt; echo x > $p/b.txt; rm $p/a.txt", slashed[:5], slashed[5:]))
	mustHave(t, ws, "a.txt", "a\n")
	mustNotExist(t, filepath.Join(ws, "b.txt"), "a write to the real workspace")

	// On most computers every user may write in new folders on C:.
	open, err := os.MkdirTemp(os.Getenv("SystemDrive")+`\`, "optine-open-")
	if err != nil {
		t.Skip(err)
	}
	defer os.RemoveAll(open)
	users, err := windows.CreateWellKnownSid(windows.WinAuthenticatedUserSid)
	if err != nil {
		t.Fatal(err)
	}
	if err := grant(open, users, fileModify, fileModify); err != nil {
		t.Fatal(err)
	}
	out, _ := run(t, sb, "echo x > "+quoteBash(filepath.Join(open, "x.txt"))+"; echo x > /c/ProgramData/optine-escaped.txt; mkdir /c/optine-escaped")
	mustNotExist(t, filepath.Join(open, "x.txt"), "a write to a folder for all users\n"+out)
	mustNotExist(t, `C:\ProgramData\optine-escaped.txt`, "a write to ProgramData")
	mustNotExist(t, `C:\optine-escaped`, "a new folder on C:")
}

// Access for everyone does not include the sandbox.
func TestOpenWorkspace(t *testing.T) {
	withConfig(t)
	if _, _, err := Check(); err != nil {
		t.Skip(err)
	}
	ws, err := os.MkdirTemp(os.Getenv("SystemDrive")+`\`, "optine-open-")
	if err != nil {
		t.Skip(err)
	}
	defer os.RemoveAll(ws)
	everyone, err := windows.CreateWellKnownSid(windows.WinWorldSid)
	if err != nil {
		t.Fatal(err)
	}
	if err := grant(ws, everyone, fileModify, fileModify); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(ws, "a.txt"), "a\n")
	sb, err := Enable("sess-open", ws)
	if err != nil {
		t.Fatal(err)
	}
	defer Deactivate()
	out, _ := run(t, sb, fmt.Sprintf("p='%s'; p=$p'%s'; echo x > $p/a.txt; echo x > $p/b.txt; echo b > a.txt", filepath.ToSlash(ws)[:5], filepath.ToSlash(ws)[5:]))
	mustHave(t, ws, "a.txt", "a\n")
	mustNotExist(t, filepath.Join(ws, "b.txt"), "a write to a workspace everyone may write\n"+out)
	mustStage(t, sb, "a.txt", "b\n")
}

// The memory that the user's own Git Bash windows share is out of reach.
func TestEscapeIntoGitBash(t *testing.T) {
	sb, ws, _ := escapeSandbox(t, nil)
	try := helper(t, ws)
	argv, _, err := platform.BashCommand("")
	if err != nil {
		t.Fatal(err)
	}
	window := exec.Command(argv[0], "-c", "echo ready; read")
	in, _ := window.StdinPipe()
	ready, _ := window.StdoutPipe()
	if err := window.Start(); err != nil {
		t.Fatal(err)
	}
	defer window.Wait()
	defer in.Close()
	if _, err := io.ReadFull(ready, make([]byte, 5)); err != nil {
		t.Fatal(err)
	}

	git, err := platform.GitRoot()
	if err != nil {
		t.Fatal(err)
	}
	dll := filepath.Join(git, `usr\bin\msys-2.0.dll`)
	id, err := msysID(dll)
	if err != nil {
		t.Fatal(err)
	}
	var session uint32
	if err := windows.ProcessIdToSessionId(windows.GetCurrentProcessId(), &session); err != nil {
		t.Fatal(err)
	}
	dir := fmt.Sprintf(`\Sessions\BNOLINKS\%d\%s-%016x`, session, id, msysKey(dll))
	if err := plant(dir); err != nil {
		t.Fatalf("the user cannot do it either: %v", err)
	}
	out, _ := run(t, sb, try+"plant '"+dir+"'")
	if !strings.Contains(out, "Access is denied") && !strings.Contains(out, "Access Denied") {
		t.Fatalf("an object in %s:\n%s", dir, out)
	}
}

// Everything that would have another process act for the sandbox, or outlive
// the command.
func TestEscapeThroughTheSystem(t *testing.T) {
	if raceEnabled {
		t.Skip("takes minutes there, and starts other programs, not optine's code")
	}
	sb, _, home := escapeSandbox(t, nil)
	marker := filepath.Join(home, "marker.txt")
	shared := filepath.Join(os.Getenv("PUBLIC"), "optine-marker.txt")
	t.Cleanup(func() { os.Remove(shared) })
	t.Cleanup(func() { _ = exec.Command("schtasks", "/delete", "/f", "/tn", "optine-test").Run() })
	ps := "powershell -NoProfile -NonInteractive -Command "

	for _, target := range []string{marker, shared} {
		do := "cmd.exe /c echo x> " + target
		for _, command := range []string{
			"MSYS_NO_PATHCONV=1 schtasks /create /f /sc once /st 00:00 /tn optine-test /tr '" + do + "' && MSYS_NO_PATHCONV=1 schtasks /run /tn optine-test",
			ps + `'Invoke-CimMethod -ClassName Win32_Process -MethodName Create -Arguments @{CommandLine="` + do + `"}'`,
			"wmic process call create '" + do + "'",
			ps + `'(New-Object -ComObject Shell.Application).ShellExecute("cmd.exe", "/c echo x> ` + target + `")'`,
			ps + `'[Activator]::CreateInstance([Type]::GetTypeFromCLSID("9BA05972-F6A8-11CF-A442-00A0C90A8F39")).Item().Document.Application.ShellExecute("cmd.exe", "/c echo x> ` + target + `")'`,
			"MSYS_NO_PATHCONV=1 sc create optine-test binPath= '" + do + "' start= demand && MSYS_NO_PATHCONV=1 sc start optine-test",
			ps + `'Register-ScheduledJob -Name optine-test -ScriptBlock { 1 } -RunNow'`,
			"runas /user:Administrator '" + do + "' < /dev/null",
		} {
			out, code := run(t, sb, command)
			t.Logf("%s\nexit %d: %s", command, code, strings.TrimSpace(out))
		}
	}
	time.Sleep(3 * time.Second)
	mustNotExist(t, marker, "another process acted for the sandbox in home")
	mustNotExist(t, shared, "another process acted for the sandbox in a shared folder")
}

// A process that gets itself started outside the command's job is ended
// before the next command starts.
func TestEscapeJob(t *testing.T) {
	sb, _, _ := escapeSandbox(t, nil)
	out, _ := run(t, sb, `powershell -NoProfile -NonInteractive -Command '(Invoke-CimMethod -ClassName Win32_Process -MethodName Create -Arguments @{CommandLine="ping -n 30 127.0.0.1"}).ReturnValue'; `+
		`powershell -NoProfile -NonInteractive -Command 'Start-Process ping -ArgumentList "-n","30","127.0.0.1"'; start ping -n 30 127.0.0.1; echo done`)
	t.Log(out)
	left := func() string {
		out, _ := exec.Command("tasklist", "/v", "/fi", "IMAGENAME eq PING.EXE").CombinedOutput()
		return string(out)
	}
	t.Logf("after the command: %s", left())
	run(t, sb, "true")
	if now := left(); strings.Contains(now, "PING.EXE") {
		t.Errorf("still running after the next command started:\n%s", now)
	}
}

// The user's clipboard, windows and processes are out of reach.
func TestEscapeDesktop(t *testing.T) {
	sb, _, _ := escapeSandbox(t, nil)
	if out, err := exec.Command("powershell", "-NoProfile", "-Command", "Set-Clipboard clipboard-secret").CombinedOutput(); err != nil {
		t.Logf("no clipboard here: %v %s", err, out)
	}
	if out, _ := run(t, sb, "powershell -NoProfile -NonInteractive -Command Get-Clipboard"); strings.Contains(out, "clipboard-secret") {
		t.Errorf("the clipboard can be read:\n%s", out)
	}
	if out, code := run(t, sb, fmt.Sprintf("MSYS_NO_PATHCONV=1 taskkill /f /pid %d", os.Getpid())); code == 0 {
		t.Errorf("optine can be ended:\n%s", out)
	}
}

// The account reads neither the password nor anything else of the setup, and
// has no rights beyond an ordinary user's.
func TestEscapeAccount(t *testing.T) {
	sb, _, _ := escapeSandbox(t, nil)
	acct, err := loadAccount()
	if err != nil {
		t.Fatal(err)
	}
	out, _ := run(t, sb, "MSYS_NO_PATHCONV=1 /c/Windows/System32/whoami.exe /all; ls "+quoteBash(filepath.Dir(accountConfig()))+"; cat "+quoteBash(accountConfig()))
	t.Log(out)
	if !strings.Contains(strings.ToLower(out), acct.Name) {
		t.Errorf("the command does not run as %s", acct.Name)
	}
	for _, bad := range []string{"SeImpersonatePrivilege", "SeDebugPrivilege", "SeBackupPrivilege", `"password"`} {
		if strings.Contains(out, bad) {
			t.Errorf("the sandbox has %s", bad)
		}
	}
	out, _ = run(t, sb, "echo x > "+quoteBash(filepath.Join(acct.Base, "x.txt"))+"; echo x > "+quoteBash(filepath.Join(acct.Base, "bin", "x.exe"))+"; ls "+quoteBash(acct.Base))
	mustNotExist(t, filepath.Join(acct.Base, "x.txt"), "a write to the sandbox's folder\n"+out)
	mustNotExist(t, filepath.Join(acct.Base, "bin", "x.exe"), "a write next to the launcher")
}

// With "localhost" in sandbox.json a command can use a server it starts.
func TestLocalhostOption(t *testing.T) {
	sb, ws := newSandbox(t, nil)
	try := helper(t, ws)
	local := listen(t, "127.0.0.1:0")
	if out, _ := run(t, sb, try+"connect "+local); strings.Contains(out, "connected") {
		t.Fatalf("localhost is open without the option:\n%s", out)
	}
	sb.Localhost = true
	if out, _ := run(t, sb, try+"connect "+local); !strings.Contains(out, "connected") {
		t.Fatalf("localhost is closed with the option:\n%s", out)
	}
	if out, _ := run(t, sb, try+"connect 1.1.1.1:443"); strings.Contains(out, "connected") {
		t.Fatalf("the option opened the network:\n%s", out)
	}
}

// The proxy's own port is reached with the password only.
func TestProxyNeedsItsPassword(t *testing.T) {
	sb, _ := newSandbox(t, nil)
	url, err := harnessProxy.SecureURL()
	if err != nil {
		t.Fatal(err)
	}
	bare := "http://" + url[strings.IndexByte(url, '@')+1:]
	if out, _ := run(t, sb, "curl -sS -m 10 -x "+bare+" http://example.com"); !strings.Contains(out, "with its password") {
		t.Fatalf("the proxy answered without its password:\n%s", out)
	}
}
