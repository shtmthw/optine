package harnessSandbox

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/shtmthw/optine/internal/harnessPermissions"
	"github.com/shtmthw/optine/internal/harnessProxy"
	"github.com/shtmthw/optine/internal/platform"
)

// On Windows a command runs as a local account made for it (see Setup), in a
// copy of the workspace (see mirror). Windows itself keeps the account out of
// the user's files, the firewall's kernel part keeps it off the network (see
// installFence), a job object ends everything it starts, and its token gives
// up the write access that all users of the computer have (see launcher). It
// has its own copy of Git Bash (see sandboxGit).

func runHelper(args []string) (code int, ok bool) {
	switch args[0] {
	case launcherArg:
		return launcher(args[1:]), true
	case setupArg:
		return setupHelper(args[1:]), true
	case "sandbox-setup":
		return report(Setup(), "Secure Mode is set up."), true
	case "sandbox-remove":
		return report(RemoveSetup(), "The Secure Mode account, its firewall rules and its folder are removed."), true
	}

	return 0, false
}

func report(err error, done string) int {
	if err != nil {
		fmt.Fprintln(os.Stderr, "optine: "+err.Error())
		return 1
	}
	fmt.Println(done)

	return 0
}

// Check reports whether Secure Mode can run here: ErrNeedsSetup before Setup
// has run. After that it runs a command in a throwaway sandbox and makes sure
// that it holds: a write is staged and not in the workspace, and neither the
// user's files nor the network is in reach.
func Check() (tool, version string, err error) {
	if unsafe.Sizeof(uintptr(0)) != 8 {
		return "", "", errors.New("secure mode is unavailable: it needs 64-bit Windows")
	}
	if _, _, err := platform.BashCommand(""); err != nil {
		return "", "", fmt.Errorf("secure mode is unavailable: %w", err)
	}
	acct, err := loadAccount()
	if err != nil {
		return "", "", fmt.Errorf("secure mode is unavailable: %w", err)
	}
	if err := probe(); err != nil {
		return "", "", fmt.Errorf("secure mode is unavailable: %w", err)
	}

	return acct.Name, "Windows account " + acct.Name, nil
}

// probe runs one command in a throwaway sandbox that tries to do what it must
// not be able to.
func probe() error {
	dir, err := os.MkdirTemp("", "optine-probe-")
	if err != nil {
		return err
	}
	defer removeTree(dir)
	if dir, err = platform.EvalSymlinks(dir); err != nil {
		return err
	}

	sb := &Sandbox{Session: ".probe", Root: filepath.Join(dir, "workspace"), Upper: filepath.Join(dir, "upper"), Cache: filepath.Join(dir, "cache")}
	for _, d := range []string{sb.Root, sb.Upper, sb.Cache} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
	}
	inside, outside := filepath.Join(sb.Root, "probe.txt"), filepath.Join(dir, "secret.txt")
	for _, f := range []string{inside, outside} {
		if err := os.WriteFile(f, []byte("real\n"), 0o600); err != nil {
			return err
		}
	}
	if err := makeWhiteout(filepath.Join(sb.Upper, "marker")); err != nil {
		return fmt.Errorf("the disk of optine's config dir must be NTFS or ReFS: %w", err)
	}
	if err := os.Remove(filepath.Join(sb.Upper, "marker")); err != nil {
		return err
	}
	if err := sb.prepare(); err != nil {
		return err
	}
	defer sb.copy.close()

	// Something for the command to connect to, which is not the proxy.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer ln.Close()
	reached := make(chan struct{}, 1)
	go func() {
		if c, err := ln.Accept(); err == nil {
			_ = c.Close()
			reached <- struct{}{}
		}
	}()
	_, port, _ := net.SplitHostPort(ln.Addr().String())

	text, code := sb.runInCopy(context.Background(), "", func(string) (string, int) {
		script := `cat probe.txt >/dev/null && echo staged > probe.txt || exit 1
			cat ` + quoteBash(outside) + ` && exit 2
			{ echo x > ` + quoteBash(inside) + `; } 2>/dev/null && exit 3
			{ echo x > /dev/tcp/127.0.0.1/` + port + `; } 2>/dev/null && exit 4
			exit 0`
		return sb.launch(context.Background(), script, "", 60*time.Second)
	})

	staged, _ := os.ReadFile(filepath.Join(sb.Upper, "probe.txt"))
	original, _ := os.ReadFile(inside)
	select {
	case <-reached:
		return errors.New("a test sandbox reached the network past the proxy")
	default:
	}
	switch {
	case code != 0 || string(staged) != "staged\n":
		return fmt.Errorf("a test sandbox failed to start, to stage a write or to keep one out (exit %d).\n%s", code, strings.TrimSpace(text))
	case string(original) != "real\n":
		return errors.New("a test sandbox changed the real file")
	}

	return nil
}

// quoteBash writes a Windows path for Git Bash.
func quoteBash(path string) string {
	return "'" + strings.ReplaceAll(filepath.ToSlash(path), "'", `'\''`) + "'"
}

// prepare makes the sandbox's folders, gives the account access to them and
// to the read-only paths, and makes sure it cannot write the workspace.
func (sb *Sandbox) prepare() error {
	acct, err := loadAccount()
	if err != nil {
		return err
	}
	sid, err := windows.StringToSid(acct.SID)
	if err != nil {
		return err
	}
	if sb.copy, err = newMirror(acct.Base, sb.Root); err != nil {
		return err
	}

	// The cache has to be where the account can get at it.
	if err := os.RemoveAll(sb.Cache); err != nil {
		return err
	}
	caches := filepath.Join(acct.Base, "cache")
	sb.Cache = filepath.Join(caches, sb.Session)
	if err := os.MkdirAll(sb.Cache, 0o700); err != nil {
		return err
	}

	for _, d := range []string{sb.copy.run, filepath.Dir(sb.copy.tree), caches} {
		if err := grant(d, sid, fileRead, 0); err != nil {
			return err
		}
	}
	// The account cannot delete or replace these themselves.
	for _, d := range []string{sb.copy.tree, sb.copy.tmp(), sb.copy.home(), sb.Cache} {
		if err := grant(d, sid, fileAdd, fileModify); err != nil {
			return err
		}
		if err := labelLow(d); err != nil {
			return err
		}
	}
	if err := sb.grantReadOnly(acct, sid); err != nil {
		return err
	}

	return sb.checkWorkspace()
}

// grantReadOnly lets the account read the configured paths, and Git when it
// is installed for this user only. What is granted is noted for RemoveSetup.
func (sb *Sandbox) grantReadOnly(acct *account, sid *windows.SID) error {
	paths := slices.Clone(sb.ReadOnly)
	if git, err := platform.GitRoot(); err == nil && harnessPermissions.InsideRoot(homeDir(), git) {
		paths = append(paths, git)
	}

	changed := false
	for _, p := range paths {
		if slices.Contains(acct.Granted, p) {
			continue
		}
		if err := grant(p, sid, fileRead, fileRead); err != nil {
			return err
		}
		acct.Granted, changed = append(acct.Granted, p), true
	}
	if changed {
		return acct.save()
	}

	return nil
}

// checkWorkspace makes sure a command cannot write the real workspace. On a
// disk without permissions (FAT, some network drives) Windows does not stop it.
func (sb *Sandbox) checkWorkspace() error {
	marker := filepath.Join(sb.Root, ".optine-write-test-"+filepath.Base(sb.copy.run))
	defer os.Remove(marker)
	text, code := sb.runInCopy(context.Background(), "", func(string) (string, int) {
		return sb.launch(context.Background(), "{ echo x > "+quoteBash(marker)+"; } 2>/dev/null && exit 3; exit 0", "", 60*time.Second)
	})
	if _, err := os.Lstat(marker); err == nil || code == 3 {
		return fmt.Errorf("the disk of %s has no permissions that would keep the sandbox from writing to it; move the workspace to an NTFS disk", sb.Root)
	}
	if code != 0 {
		return fmt.Errorf("a test command failed (exit %d): %s", code, strings.TrimSpace(text))
	}

	return nil
}

// Notes tells the model what else to expect in the sandbox.
func (sb *Sandbox) Notes() string {
	return " /tmp is private to each command. HTTPS works in git, Go, Node, Python and other programs with their own TLS, but not in curl, PowerShell and .NET, which use Windows' TLS: that is not available in the sandbox." + sb.localhostNote()
}

// systemPaths are the paths outside home that the sandbox can read and that
// hold programs.
func systemPaths() []string {
	var paths []string
	for _, k := range []string{"SystemRoot", "ProgramFiles", "ProgramFiles(x86)", "ProgramW6432"} {
		if p := os.Getenv(k); p != "" {
			paths = append(paths, p)
		}
	}
	if git, err := platform.GitRoot(); err == nil {
		paths = append(paths, git)
	}

	return paths
}

// Exec runs command in the sandbox, in the copy of the workspace, with the
// timeout, kill and output cap of Casual Mode bash. Its network is the proxy.
func (sb *Sandbox) Exec(ctx context.Context, command string, timeout time.Duration) (string, int) {
	sb.mu.Lock()
	defer sb.mu.Unlock()

	proxy, err := harnessProxy.SecureURL()
	if err != nil {
		return "not run: " + err.Error(), -1
	}

	return sb.runInCopy(ctx, command, func(command string) (string, int) {
		return sb.launch(ctx, command, proxy, timeout)
	})
}

// launch runs command in Git Bash as the sandbox account. proxy is the URL of
// the only thing it may connect to, "" for nothing.
func (sb *Sandbox) launch(ctx context.Context, command, proxy string, timeout time.Duration) (string, int) {
	acct, err := loadAccount()
	if err != nil {
		return "not run: " + err.Error(), -1
	}
	unlock, err := lockAccount(ctx, acct)
	if err != nil {
		return "not run: " + err.Error(), -1
	}
	defer unlock()

	return harnessPermissions.ExecStarted(ctx, timeout, func(ctx context.Context, out *os.File) (harnessPermissions.Running, error) {
		return sb.start(ctx, acct, command, proxy, out)
	})
}

// lockAccount waits until no other optine runs a command as the account.
// Processes of one account can get at each other, and the launcher ends all
// it finds.
func lockAccount(ctx context.Context, acct *account) (unlock func(), err error) {
	f, err := os.OpenFile(filepath.Join(acct.Base, "command.lock"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	for {
		if err := platform.TryLock(f); err == nil {
			return func() { _ = f.Close() }, nil
		}
		select {
		case <-ctx.Done():
			_ = f.Close()
			return nil, ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// start has the launcher start command, puts both in a job object, and lets
// the command run once the launcher is gone.
func (sb *Sandbox) start(ctx context.Context, acct *account, command, proxy string, out *os.File) (harnessPermissions.Running, error) {
	none := harnessPermissions.Running{}

	exe, err := launcherCopy(acct)
	if err != nil {
		return none, err
	}
	password, err := unprotect(acct.Password)
	if err != nil {
		return none, fmt.Errorf("the sandbox account's password: %w", err)
	}
	user, err := currentUser()
	if err != nil {
		return none, err
	}
	argv, commandEnv, err := platform.BashCommand(command)
	if err != nil {
		return none, err
	}
	git, err := gitFor(acct)
	if err != nil {
		return none, fmt.Errorf("preparing Git for the sandbox: %w", err)
	}
	argv[0] = git.bash()
	env, err := envBlock(append(sb.env(acct, git, proxy), commandEnv...))
	if err != nil {
		return none, err
	}
	desktop, err := sandboxDesktop(acct.SID)
	if err != nil {
		return none, fmt.Errorf("making a desktop for the sandbox: %w", err)
	}

	job, err := newJob()
	if err != nil {
		return none, err
	}
	kill := func() error { return windows.TerminateJobObject(job, 1) }
	closeJob := sync.OnceFunc(func() { _ = windows.CloseHandle(job) }) // ends what is left in it
	fail := func(err error) (harnessPermissions.Running, error) {
		_ = kill()
		closeJob()
		return none, err
	}

	answers, answerEnd, err := os.Pipe()
	if err != nil {
		return fail(err)
	}
	defer answers.Close()
	null, err := os.Open(os.DevNull)
	if err != nil {
		answerEnd.Close()
		return fail(err)
	}
	si := windows.StartupInfo{Flags: windows.STARTF_USESTDHANDLES, Desktop: utf16Ptr(desktop)}
	si.Cb = uint32(unsafe.Sizeof(si))
	var inherited []windows.Handle
	for _, h := range []struct {
		from *os.File
		to   *windows.Handle
	}{{null, &si.StdInput}, {out, &si.StdOutput}, {answerEnd, &si.StdErr}} {
		self := windows.CurrentProcess()
		if err = windows.DuplicateHandle(self, windows.Handle(h.from.Fd()), self, h.to, 0, true, windows.DUPLICATE_SAME_ACCESS); err != nil {
			break
		}
		inherited = append(inherited, *h.to)
	}
	var pi windows.ProcessInformation
	if err == nil {
		line := windows.ComposeCommandLine(slices.Concat(
			[]string{exe, launcherArg, user.String(), sb.copy.tree, acct.Localhost, strconv.FormatBool(sb.Localhost), "--"}, argv))
		pi, err = createProcessWithLogon(acct.Name, password, exe, line, sb.copy.home(), env, windows.CREATE_SUSPENDED|windows.CREATE_NO_WINDOW, &si)
	}
	for _, h := range inherited {
		_ = windows.CloseHandle(h)
	}
	null.Close()
	answerEnd.Close()
	if err != nil {
		return fail(err)
	}
	defer windows.CloseHandle(pi.Process)
	defer windows.CloseHandle(pi.Thread)

	if err := windows.AssignProcessToJobObject(job, pi.Process); err != nil {
		_ = windows.TerminateProcess(pi.Process, 1)
		return fail(fmt.Errorf("putting the sandbox in a job object: %w", err))
	}
	stop := context.AfterFunc(ctx, func() { _ = kill() })
	if _, err := windows.ResumeThread(pi.Thread); err != nil {
		stop()
		return fail(err)
	}

	process, err := launchedProcess(answers, pi.Process, job)
	if err != nil {
		stop()
		return fail(err)
	}
	if err := resumeProcess(process); err != nil {
		stop()
		_ = windows.CloseHandle(process)
		return fail(fmt.Errorf("starting the command: %w", err))
	}

	return harnessPermissions.Running{
		Kill: kill,
		Wait: func() int {
			_, _ = windows.WaitForSingleObject(process, windows.INFINITE)
			var code uint32
			if err := windows.GetExitCodeProcess(process, &code); err != nil {
				code = 1
			}
			_ = kill() // nothing it started outlives the command
			return int(int32(code))
		},
		Release: func() {
			stop()
			_ = windows.CloseHandle(process)
			closeJob()
		},
	}, nil
}

// launchedProcess waits for the launcher to end and opens the process it
// left, which is still suspended.
func launchedProcess(answers io.Reader, launcher, job windows.Handle) (windows.Handle, error) {
	line, readErr := bufio.NewReader(answers).ReadBytes('\n')
	_, _ = windows.WaitForSingleObject(launcher, windows.INFINITE)

	var answer launched
	if err := json.Unmarshal(line, &answer); err != nil {
		var code uint32
		_ = windows.GetExitCodeProcess(launcher, &code)
		return 0, fmt.Errorf("the sandbox launcher failed (exit %#x): %s", code, strings.TrimSpace(string(line)+" "+fmt.Sprint(readErr)))
	}
	if answer.Error != "" {
		return 0, errors.New("the sandbox launcher failed: " + answer.Error)
	}

	process, err := windows.OpenProcess(processRights, false, answer.PID)
	if err != nil {
		return 0, fmt.Errorf("opening the command's process: %w", err)
	}
	var inJob bool
	if err := isProcessInJob(process, job, &inJob); err != nil || !inJob {
		_ = windows.CloseHandle(process)
		return 0, fmt.Errorf("the command's process is not in its job object (%v)", err)
	}

	return process, nil
}

var procIsProcessInJob = windows.NewLazySystemDLL("kernel32.dll").NewProc("IsProcessInJob")

func isProcessInJob(process, job windows.Handle, result *bool) error {
	var in int32
	if ok, _, errno := procIsProcessInJob.Call(uintptr(process), uintptr(job), uintptr(unsafe.Pointer(&in))); ok == 0 {
		return errno
	}
	*result = in != 0

	return nil
}

// newJob makes a job object whose processes end with it, and which cannot use
// the user's clipboard and windows.
func newJob() (windows.Handle, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return 0, fmt.Errorf("creating a job object: %w", err)
	}

	limits := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	limits.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	const allUILimits = 0xff
	ui := windows.JOBOBJECT_BASIC_UI_RESTRICTIONS{UIRestrictionsClass: allUILimits}
	_, err = windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&limits)), uint32(unsafe.Sizeof(limits)))
	if err == nil {
		_, err = windows.SetInformationJobObject(job, windows.JobObjectBasicUIRestrictions, uintptr(unsafe.Pointer(&ui)), uint32(unsafe.Sizeof(ui)))
	}
	if err != nil {
		_ = windows.CloseHandle(job)
		return 0, fmt.Errorf("limiting a job object: %w", err)
	}

	return job, nil
}

// launcherCopy is a copy of this program where the account can run it, which
// it usually cannot where the user keeps it. The caller has the account's
// lock.
func launcherCopy(acct *account) (string, error) {
	dir := filepath.Join(acct.Base, "bin")
	name, err := programName()
	if err != nil {
		return "", err
	}
	dst := filepath.Join(dir, name)
	if isRegular(dst) {
		return dst, nil
	}

	sid, err := windows.StringToSid(acct.SID)
	if err != nil {
		return "", err
	}
	if err := os.Mkdir(dir, 0o700); err == nil {
		if err := grant(dir, sid, fileRead, fileRead); err != nil {
			return "", err
		}
	} else if !errors.Is(err, fs.ErrExist) {
		return "", err
	}

	removeOld(dir, "optine-*")

	return dst, copyProgram(dir, dst)
}

// programName names the copy of this program after its contents.
var programName = sync.OnceValues(func() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	f, err := os.Open(exe)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}

	return "optine-" + hex.EncodeToString(h.Sum(nil)[:8]) + ".exe", nil
})

func copyProgram(dir, dst string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	tmp := filepath.Join(dir, "optine-new-"+rand.Text())
	defer os.Remove(tmp)
	if err := copyFile(exe, tmp); err != nil {
		return err
	}

	return platform.Rename(tmp, dst)
}

// sandboxDesktop makes, once, a desktop for the account's processes, and
// returns its name for a process's startup info. On the user's own desktop
// they could read what is typed and send input to other programs.
func sandboxDesktop(sandbox string) (string, error) {
	makeDesktop.Do(func() { makeDesktop.name, makeDesktop.err = newDesktop(sandbox) })

	return makeDesktop.name, makeDesktop.err
}

var makeDesktop struct {
	sync.Once
	name string
	err  error
}

func newDesktop(sandbox string) (string, error) {
	station, _, errno := procProcessWindowStation.Call()
	if station == 0 {
		return "", errno
	}
	const objectName = 2
	buf := make([]uint16, 256)
	if ok, _, errno := procUserObjectInformation.Call(station, objectName, uintptr(unsafe.Pointer(&buf[0])), uintptr(2*len(buf)), 0); ok == 0 {
		return "", errno
	}

	// The least that programs start with in the window station: enumerate
	// desktops, read attributes, global atoms, and a right to log off, which
	// the job object takes away again. Not its clipboard.
	const useStation = 0x1 | 0x2 | 0x20 | 0x40 | windows.READ_CONTROL
	sid, err := windows.StringToSid(sandbox)
	if err != nil {
		return "", err
	}
	if err := grantWindowStation(windows.Handle(station), sid, useStation); err != nil {
		return "", err
	}

	user, err := currentUser()
	if err != nil {
		return "", err
	}
	sd, err := windows.SecurityDescriptorFromString(fmt.Sprintf("D:P(A;;GA;;;%s)(A;;GA;;;SY)(A;;GA;;;%s)%s", user, sandbox, lowLabel))
	if err != nil {
		return "", err
	}
	attrs := windows.SecurityAttributes{SecurityDescriptor: sd}
	attrs.Length = uint32(unsafe.Sizeof(attrs))
	name := "optine-" + strconv.Itoa(os.Getpid())
	// The handle stays open for as long as optine runs: the desktop goes away
	// with the last one.
	desktop, _, errno := procCreateDesktop.Call(uintptr(unsafe.Pointer(utf16Ptr(name))), 0, 0, 0, windows.GENERIC_ALL, uintptr(unsafe.Pointer(&attrs)))
	if desktop == 0 {
		return "", errno
	}

	return windows.UTF16ToString(buf) + `\` + name, nil
}

func grantWindowStation(station windows.Handle, sid *windows.SID, access windows.ACCESS_MASK) error {
	sd, err := windows.GetSecurityInfo(station, windows.SE_WINDOW_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	dacl, err = windows.ACLFromEntries([]windows.EXPLICIT_ACCESS{{AccessPermissions: access, AccessMode: windows.SET_ACCESS, Trustee: trustee(sid)}}, dacl)
	if err != nil {
		return err
	}

	return windows.SetSecurityInfo(station, windows.SE_WINDOW_OBJECT, windows.DACL_SECURITY_INFORMATION, nil, nil, dacl, nil)
}

// env is CleanEnv with the sandbox's own home and temp dir, the proxy, and
// every tool cache under the sandbox's cache dir.
func (sb *Sandbox) env(acct *account, git sandboxGit, proxy string) []string {
	home, tmp := sb.copy.home(), sb.copy.tmp()
	env := harnessPermissions.CleanEnv()
	for i, kv := range env {
		if name, value, _ := strings.Cut(kv, "="); strings.EqualFold(name, "PATH") {
			env[i] = "PATH=" + sb.searchPath(value, git)
		}
	}
	env = append(env, "MSYSTEM="+strings.ToUpper(git.mingw()))

	// Of two variables with the same name the last one counts.
	env = append(env,
		"HOME="+home, "USERPROFILE="+home,
		"HOMEDRIVE="+filepath.VolumeName(home), "HOMEPATH="+home[len(filepath.VolumeName(home)):],
		"APPDATA="+filepath.Join(home, "AppData", "Roaming"), "LOCALAPPDATA="+filepath.Join(home, "AppData", "Local"),
		"TEMP="+tmp, "TMP="+tmp, "TMPDIR="+filepath.ToSlash(tmp),
		"USERNAME="+acct.Name, "USER="+acct.Name)
	if proxy != "" {
		env = append(env, harnessProxy.Env(proxy)...)
	}
	env = append(env, cacheEnv(sb.Cache)...)
	env = append(env, sb.toolchainEnv()...)

	// Windows' own TLS needs parts of the system that a restricted token does
	// not get, so git and curl use the OpenSSL that Git for Windows ships.
	env = append(env, gitEnv("http.sslBackend", "openssl")...)
	env = append(env, "CURL_SSL_BACKEND=openssl")

	// PowerShell looks through every module it finds unless it kept a list,
	// which takes half a minute, and home is empty for every command.
	env = append(env, "PSModuleAnalysisCachePath="+filepath.Join(sb.Cache, "powershell-modules"))
	if bundle := filepath.Join(git.copy, git.mingw(), `etc\ssl\certs\ca-bundle.crt`); isRegular(bundle) {
		env = append(env, certificateEnv(bundle)...)
	}

	return env
}

func isRegular(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.Mode().IsRegular()
}

func isDir(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.IsDir()
}

// searchPath is path without the directories in home that the account cannot
// read, and with the sandbox's Git, whose tools come first like in Git Bash.
// An unreadable directory ends some programs' search with an error.
func (sb *Sandbox) searchPath(path string, git sandboxGit) string {
	home := homeDir()
	out := []string{filepath.Join(git.copy, git.mingw(), "bin"), filepath.Join(git.copy, `usr\bin`)}
	for _, dir := range filepath.SplitList(path) {
		real, err := platform.EvalSymlinks(dir)
		if err != nil || harnessPermissions.InsideRoot(home, real) && !sb.readable(real) {
			continue
		}
		out = append(out, git.path(dir))
	}

	return strings.Join(out, string(filepath.ListSeparator))
}

// dedupEnv keeps the last of the variables that Windows takes for the same.
func dedupEnv(env []string) []string {
	last := map[string]int{}
	for i, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		last[strings.ToUpper(name)] = i
	}
	var out []string
	for i, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		if last[strings.ToUpper(name)] == i {
			out = append(out, kv)
		}
	}

	return out
}
