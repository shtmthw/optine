package harnessSandbox

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"

	"github.com/shtmthw/optine/internal/harnessPermissions"
	"github.com/shtmthw/optine/internal/platform"
)

// On Windows the sandbox is a local account of its own. That account, the
// firewall rules that fence it in and the folder it works in take
// administrator rights to make, so they are made once, by Setup, after the
// user agreed. Running commands takes no special rights afterwards.

// setupVersion goes up when an older setup is not good enough any more.
const setupVersion = 1

// account is what Setup made. It is kept in optine's config dir, where the
// agent may not write it.
type account struct {
	Name      string   `json:"name"`
	SID       string   `json:"sid"`
	Password  []byte   `json:"password"`  // encrypted for this Windows user (DPAPI)
	Localhost string   `json:"localhost"` // SID of the group whose members may use loopback
	Base      string   `json:"base"`      // the folder the account works in
	Version   int      `json:"version"`
	Granted   []string `json:"granted,omitempty"` // read-only paths the account was given access to
}

// accountConfig is where account is kept. A variable for the tests: they use
// a config dir of their own, but there is only one setup to test with.
var accountConfig = func() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		return ""
	}

	return filepath.Join(dir, "optine", harnessPermissions.SandboxAccountName)
}

// loadAccount returns what Setup made, or ErrNeedsSetup.
func loadAccount() (*account, error) {
	path := accountConfig()
	if path == "" {
		return nil, errors.New("optine config dir unavailable")
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrNeedsSetup
	}
	if err != nil {
		return nil, err
	}

	var acct account
	if err := json.Unmarshal(data, &acct); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if acct.Version != setupVersion {
		return nil, ErrNeedsSetup
	}
	sid, err := localUser(acct.Name)
	if err != nil || sid.String() != acct.SID {
		return nil, ErrNeedsSetup // removed, or another account by now
	}
	if fi, err := os.Stat(acct.Base); err != nil || !fi.IsDir() {
		return nil, ErrNeedsSetup
	}

	return &acct, nil
}

func (acct *account) save() error {
	data, err := json.MarshalIndent(acct, "", "  ")
	if err != nil {
		return err
	}

	return os.WriteFile(accountConfig(), append(data, '\n'), 0o600)
}

// localUser is the SID of a local account.
func localUser(name string) (*windows.SID, error) {
	host, err := windows.ComputerName()
	if err != nil {
		return nil, err
	}
	sid, _, kind, err := windows.LookupSID("", host+`\`+name)
	if err != nil {
		return nil, err
	}
	if kind != windows.SidTypeUser {
		return nil, fmt.Errorf("%s is not a user account", name)
	}

	return sid, nil
}

func currentUser() (*windows.SID, error) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, err
	}

	return user.User.Sid.Copy()
}

// Every Windows user gets an account of their own, so the sandboxes of two
// users cannot see each other's files.
func accountName(user *windows.SID) string {
	sum := sha256.Sum256([]byte(user.String()))

	return "optine-" + hex.EncodeToString(sum[:5])
}

// setupRequest is what the elevated half of Setup is asked to do.
type setupRequest struct {
	User     string `json:"user"` // SID
	Password []byte `json:"password,omitempty"`
	Remove   bool   `json:"remove,omitempty"`
}

const setupArg = "__sandbox-setup"

// Setup makes the account, the firewall rules and the folder Secure Mode
// needs, asking for administrator rights through Windows. Running it again
// repairs what is missing.
func Setup() error {
	user, err := currentUser()
	if err != nil {
		return err
	}
	password := newPassword()
	secret, err := protect(password, false)
	if err != nil {
		return err
	}

	granted := []string(nil)
	if old, err := loadAccount(); err == nil {
		granted = old.Granted
	}

	// The elevated process may run as another user, who cannot decrypt what
	// is encrypted for this one. The file is only readable by this user and
	// administrators, and gone when Setup returns.
	shared, err := protect(password, true)
	if err != nil {
		return err
	}
	if err := elevate(setupRequest{User: user.String(), Password: shared}); err != nil {
		return err
	}

	name := accountName(user)
	sid, err := localUser(name)
	if err != nil {
		return fmt.Errorf("the account %s is missing after the setup: %w", name, err)
	}
	localhost, _, _, err := windows.LookupSID("", localhostGroup)
	if err != nil {
		return fmt.Errorf("the group %s is missing after the setup: %w", localhostGroup, err)
	}
	base, err := baseDir(name)
	if err != nil {
		return err
	}
	acct := &account{Name: name, SID: sid.String(), Password: secret, Localhost: localhost.String(), Base: base, Version: setupVersion, Granted: granted}

	return acct.save()
}

// RemoveSetup undoes Setup: the account and its access to files, the firewall
// rules and the folder are gone afterwards. Staged changes stay.
func RemoveSetup() error {
	user, err := currentUser()
	if err != nil {
		return err
	}
	if acct, err := loadAccount(); err == nil {
		if sid, err := windows.StringToSid(acct.SID); err == nil {
			for _, path := range acct.Granted {
				if err := revoke(path, sid); err != nil && !errors.Is(err, fs.ErrNotExist) {
					return fmt.Errorf("taking back access to %s: %w", path, err)
				}
			}
		}
	}
	if err := elevate(setupRequest{User: user.String(), Remove: true}); err != nil {
		return err
	}
	if err := os.Remove(accountConfig()); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}

	return nil
}

// elevate has an administrator process carry out req: this one when it is
// elevated already, otherwise a new one that Windows asks the user about.
func elevate(req setupRequest) error {
	if windows.GetCurrentProcessToken().IsElevated() {
		return carryOut(req)
	}

	path := accountConfig() + ".request"
	data, err := json.Marshal(req)
	if err != nil {
		return err
	}
	result := path + ".result"
	defer os.Remove(path)
	defer os.Remove(result)
	_ = os.Remove(result)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return err
	}

	exe, err := os.Executable()
	if err != nil {
		return err
	}
	code, err := runElevated(exe, setupArg+" "+syscall.EscapeArg(path))
	if errors.Is(err, windows.ERROR_CANCELLED) {
		return errors.New("the administrator prompt was declined")
	}
	if err != nil {
		return err
	}
	if code != 0 {
		text, _ := os.ReadFile(result)
		return fmt.Errorf("the setup failed (exit %d): %s", code, strings.TrimSpace(string(text)))
	}

	return nil
}

// setupHelper is the elevated process.
func setupHelper(args []string) int {
	if len(args) != 1 {
		return 2
	}
	err := func() error {
		data, err := os.ReadFile(args[0])
		if err != nil {
			return err
		}
		var req setupRequest
		if err := json.Unmarshal(data, &req); err != nil {
			return err
		}
		return carryOut(req)
	}()
	if err != nil {
		_ = os.WriteFile(args[0]+".result", []byte(err.Error()), 0o600)
		return 1
	}

	return 0
}

func carryOut(req setupRequest) error {
	user, err := windows.StringToSid(req.User)
	if err != nil {
		return fmt.Errorf("user %q: %w", req.User, err)
	}
	name := accountName(user)
	base, err := baseDir(name)
	if err != nil {
		return err
	}

	if req.Remove {
		sid, err := localUser(name)
		if err == nil {
			if err := removeFence(sid); err != nil {
				return fmt.Errorf("removing the firewall rules: %w", err)
			}
		}
		if err := deleteAccount(name); err != nil {
			return err
		}
		if err := removeTree(base); err != nil {
			return err
		}
		_ = os.Remove(filepath.Dir(base)) // when no other user's is left

		return nil
	}

	password, err := unprotect(req.Password)
	if err != nil {
		return fmt.Errorf("the password: %w", err)
	}
	// The fence goes up before the account's password is known to anyone.
	if err := createAccount(name, newPassword()); err != nil {
		return err
	}
	sid, err := localUser(name)
	if err != nil {
		return err
	}
	localhost, _, _, err := windows.LookupSID("", localhostGroup)
	if err != nil {
		return err
	}
	if err := installFence(sid, localhost); err != nil {
		return fmt.Errorf("adding the firewall rules: %w", err)
	}
	if err := makeBase(base, user, sid); err != nil {
		return fmt.Errorf("making %s: %w", base, err)
	}

	return setPassword(name, password)
}

// localhostGroup is the group a command's token keeps when the user allowed
// it to use this machine's own ports. The account is its only member.
const localhostGroup = "optine-localhost"

const (
	nerrGroupExists = syscall.Errno(2223)
	nerrUserExists  = syscall.Errno(2224)
	nerrNoUser      = syscall.Errno(2221)
	nerrNoGroup     = syscall.Errno(2220)
)

type userInfo1 struct {
	name, password    *uint16
	passwordAge, priv uint32
	homeDir, comment  *uint16
	flags             uint32
	scriptPath        *uint16
}

type localGroupInfo1 struct{ name, comment *uint16 }

func createAccount(name, password string) error {
	const (
		privUser     = 1
		script       = 0x1
		cannotChange = 0x40
		normal       = 0x200
		neverExpires = 0x10000
	)
	info := userInfo1{
		name:     utf16Ptr(name),
		password: utf16Ptr(password),
		priv:     privUser,
		comment:  utf16Ptr("Runs commands for optine's Secure Mode"),
		flags:    script | normal | cannotChange | neverExpires,
	}
	status := netStatus(procUserAdd, 0, 1, uintptr(unsafe.Pointer(&info)), 0)
	switch status {
	case 0:
	case nerrUserExists:
		if err := setPassword(name, password); err != nil {
			return err
		}
	default:
		return fmt.Errorf("creating the account %s: %w", name, status)
	}

	users, err := windows.CreateWellKnownSid(windows.WinBuiltinUsersSid)
	if err != nil {
		return err
	}
	usersName, _, _, err := users.LookupAccount("") // it has another name in every language
	if err != nil {
		return err
	}
	group := localGroupInfo1{utf16Ptr(localhostGroup), utf16Ptr("Accounts of optine's Secure Mode, for its firewall rules")}
	if status := netStatus(procLocalGroupAdd, 0, 1, uintptr(unsafe.Pointer(&group)), 0); status != 0 && status != nerrGroupExists && status != windows.ERROR_ALIAS_EXISTS {
		return fmt.Errorf("creating the group %s: %w", localhostGroup, status)
	}
	for _, g := range []string{usersName, localhostGroup} {
		member := utf16Ptr(name)
		status := netStatus(procLocalGroupAddMembers, 0, uintptr(unsafe.Pointer(utf16Ptr(g))), 3, uintptr(unsafe.Pointer(&member)), 1)
		if status != 0 && status != windows.ERROR_MEMBER_IN_ALIAS {
			return fmt.Errorf("adding %s to the group %s: %w", name, g, status)
		}
	}

	return hideFromLogin(name, true)
}

func setPassword(name, password string) error {
	info := utf16Ptr(password)
	if status := netStatus(procUserSetInfo, 0, uintptr(unsafe.Pointer(utf16Ptr(name))), 1003, uintptr(unsafe.Pointer(&info)), 0); status != 0 {
		return fmt.Errorf("setting the password of %s: %w", name, status)
	}

	return nil
}

func deleteAccount(name string) error {
	if status := netStatus(procUserDel, 0, uintptr(unsafe.Pointer(utf16Ptr(name)))); status != 0 && status != nerrNoUser {
		return fmt.Errorf("deleting the account %s: %w", name, status)
	}
	if err := hideFromLogin(name, false); err != nil {
		return err
	}
	if others, err := filepath.Glob(filepath.Join(filepath.Dir(must(baseDir(name))), "optine-*")); err == nil && len(others) > 1 {
		return nil // another Windows user's account is still in the group
	}
	if status := netStatus(procLocalGroupDel, 0, uintptr(unsafe.Pointer(utf16Ptr(localhostGroup)))); status != 0 && status != nerrNoGroup && status != windows.ERROR_NO_SUCH_ALIAS {
		return fmt.Errorf("deleting the group %s: %w", localhostGroup, status)
	}

	return nil
}

func must(s string, err error) string {
	if err != nil {
		return ""
	}

	return s
}

// hideFromLogin keeps the account off the login screen.
func hideFromLogin(name string, hide bool) error {
	const path = `SOFTWARE\Microsoft\Windows NT\CurrentVersion\Winlogon\SpecialAccounts\UserList`
	key, _, err := registry.CreateKey(registry.LOCAL_MACHINE, path, registry.SET_VALUE)
	if err != nil {
		return fmt.Errorf("login screen settings: %w", err)
	}
	defer key.Close()
	if hide {
		return key.SetDWordValue(name, 0)
	}
	if err := key.DeleteValue(name); err != nil && !errors.Is(err, registry.ErrNotExist) {
		return err
	}

	return nil
}

// baseDir is the folder an account works in. It is not in the user's profile:
// the account cannot see the folders on the way there, and many programs look
// at every parent of a path.
func baseDir(name string) (string, error) {
	programData, err := windows.KnownFolderPath(windows.FOLDERID_ProgramData, 0)
	if err != nil {
		return "", err
	}

	return filepath.Join(programData, "optine", name), nil
}

// makeBase makes base, which holds nothing the account can write by itself.
// optine gives it access to the parts it needs.
func makeBase(base string, user, sandbox *windows.SID) error {
	parent := filepath.Dir(base)
	for _, d := range []struct{ path, sddl string }{
		// Owned by the administrators, so that nobody who made the folder
		// first keeps a say in it.
		{parent, "O:BAD:PAI(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;;0x1200a9;;;BU)"},
		{base, fmt.Sprintf("O:BAD:PAI(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;FA;;;%s)(A;;0x1200a9;;;%s)", user, sandbox)},
	} {
		if err := os.Mkdir(d.path, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
			return err
		}
		if fi, err := os.Lstat(d.path); err != nil {
			return err
		} else if !fi.IsDir() || platform.IsLink(d.path, fi) {
			return fmt.Errorf("%s is not a folder", d.path)
		}
		sd, err := windows.SecurityDescriptorFromString(d.sddl)
		if err != nil {
			return err
		}
		owner, _, err := sd.Owner()
		if err != nil {
			return err
		}
		dacl, _, err := sd.DACL()
		if err != nil {
			return err
		}
		if err := windows.SetNamedSecurityInfo(d.path, windows.SE_FILE_OBJECT,
			windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION,
			owner, nil, dacl, nil); err != nil {
			return err
		}
	}

	return nil
}

// newPassword satisfies every password policy that asks for a mix.
func newPassword() string { return rand.Text() + "-a1Z" }

// protect encrypts s so that only this Windows user can read it, or with
// anyUser, everyone on this machine.
func protect(s string, anyUser bool) ([]byte, error) {
	flags := uint32(windows.CRYPTPROTECT_UI_FORBIDDEN)
	if anyUser {
		flags |= windows.CRYPTPROTECT_LOCAL_MACHINE
	}
	in := []byte(s)
	var out windows.DataBlob
	if err := windows.CryptProtectData(&windows.DataBlob{Size: uint32(len(in)), Data: &in[0]}, nil, nil, 0, nil, flags, &out); err != nil {
		return nil, err
	}

	return takeBlob(out), nil
}

func unprotect(data []byte) (string, error) {
	if len(data) == 0 {
		return "", errors.New("nothing to decrypt")
	}
	var out windows.DataBlob
	if err := windows.CryptUnprotectData(&windows.DataBlob{Size: uint32(len(data)), Data: &data[0]}, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out); err != nil {
		return "", err
	}

	return string(takeBlob(out)), nil
}

func takeBlob(b windows.DataBlob) []byte {
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(b.Data)))

	return append([]byte(nil), unsafe.Slice(b.Data, b.Size)...)
}

type shellExecuteInfo struct {
	size        uint32
	mask        uint32
	window      windows.Handle
	verb, file  *uint16
	params, dir *uint16
	show        int32
	instance    windows.Handle
	idList      uintptr
	class       *uint16
	classKey    windows.Handle
	hotKey      uint32
	icon        windows.Handle
	process     windows.Handle
}

// runElevated runs exe as administrator, after Windows asked the user, and
// waits for it.
func runElevated(exe, params string) (exitCode uint32, err error) {
	const noCloseProcess, noAsync = 0x40, 0x100
	info := shellExecuteInfo{
		mask:   noCloseProcess | noAsync,
		verb:   utf16Ptr("runas"),
		file:   utf16Ptr(exe),
		params: utf16Ptr(params),
		dir:    utf16Ptr(filepath.Dir(exe)),
	}
	info.size = uint32(unsafe.Sizeof(info))
	if ok, _, errno := procShellExecuteEx.Call(uintptr(unsafe.Pointer(&info))); ok == 0 {
		return 0, errno
	}
	defer windows.CloseHandle(info.process)

	if _, err := windows.WaitForSingleObject(info.process, windows.INFINITE); err != nil {
		return 0, err
	}
	err = windows.GetExitCodeProcess(info.process, &exitCode)

	return exitCode, err
}
