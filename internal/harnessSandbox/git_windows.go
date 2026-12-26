package harnessSandbox

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/shtmthw/optine/internal/harnessPermissions"
	"github.com/shtmthw/optine/internal/platform"
)

// The programs of Git Bash share memory with each other. They find it in a
// directory of kernel objects, named after the path of their msys-2.0.dll,
// which the first of them makes. The sandbox account may not make one in the
// user's desktop session, and must not use the one of the user's own Git Bash
// windows: what it left there would end up in their programs. So the sandbox
// has a copy of the DLL and the programs next to it (Git's usr\bin) with
// junctions to the rest of Git, and optine makes the directory for it.

// sandboxGit is the Git for Windows folder and the sandbox's version of it.
type sandboxGit struct{ root, copy string }

// path is p as the sandbox has it.
func (g sandboxGit) path(p string) string {
	if g.copy == "" || !harnessPermissions.InsideRoot(g.root, p) {
		return p
	}
	rel, err := filepath.Rel(g.root, p)
	if err != nil {
		return p
	}

	return filepath.Join(g.copy, rel)
}

func (g sandboxGit) bash() string { return filepath.Join(g.copy, `usr\bin\bash.exe`) }
func (g sandboxGit) msys() string { return filepath.Join(g.copy, `usr\bin\msys-2.0.dll`) }

// mingw is the folder with Git's own programs, named after the processor they
// are for.
func (g sandboxGit) mingw() string {
	for _, name := range []string{"clangarm64", "mingw64"} {
		if isDir(filepath.Join(g.root, name)) {
			return name
		}
	}

	return "mingw32"
}

var prepared struct {
	sync.Mutex
	gits map[sandboxGit]windows.Handle // the directory, open for as long as optine runs
}

// gitFor prepares Git for the account. The caller has the account's lock.
func gitFor(acct *account) (sandboxGit, error) {
	root, err := platform.GitRoot()
	if err != nil {
		return sandboxGit{}, err
	}
	// An update of Git gets a copy of its own.
	fi, err := os.Stat(filepath.Join(root, `usr\bin\msys-2.0.dll`))
	if err != nil {
		return sandboxGit{}, err
	}
	name := sha256.Sum256(fmt.Appendf(nil, "%s %d %d", strings.ToLower(root), fi.Size(), fi.ModTime().UnixNano()))
	git := sandboxGit{root: root, copy: filepath.Join(acct.Base, "git-"+hex.EncodeToString(name[:4]))}

	prepared.Lock()
	defer prepared.Unlock()
	if !isDir(git.copy) {
		removeOld(acct.Base, "git-*")
		if err := copyGit(git, acct); err != nil {
			return git, fmt.Errorf("copying Git's programs: %w", err)
		}
	}
	if _, ok := prepared.gits[git]; ok {
		return git, nil
	}
	dir, err := shareMsys(git, acct.SID)
	if err != nil {
		return git, err
	}
	if prepared.gits == nil {
		prepared.gits = map[sandboxGit]windows.Handle{}
	}
	prepared.gits[git] = dir

	return git, nil
}

// removeOld removes what an older version left in dir. What is still in use
// comes back with the next command that needs it.
func removeOld(dir, pattern string) {
	old, _ := filepath.Glob(filepath.Join(dir, pattern))
	for _, p := range old {
		if fi, err := os.Lstat(p); err == nil && time.Since(fi.ModTime()) > 24*time.Hour {
			_ = os.RemoveAll(p)
		}
	}
}

// copyGit makes the sandbox's version of Git in one step.
func copyGit(git sandboxGit, acct *account) error {
	sid, err := windows.StringToSid(acct.SID)
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp(acct.Base, "git-new-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	if err := grant(dir, sid, fileRead, fileRead); err != nil {
		return err
	}
	if err := copyTools(git.root, dir); err != nil {
		return err
	}

	return platform.Rename(dir, git.copy)
}

// copyTools copies usr\bin of the Git in root to dst and links to its other
// folders.
func copyTools(root, dst string) error {
	bin := filepath.Join("usr", "bin")
	if err := os.MkdirAll(filepath.Join(dst, bin), 0o700); err != nil {
		return err
	}
	for _, parent := range []string{"", "usr"} {
		entries, err := os.ReadDir(filepath.Join(root, parent))
		if err != nil {
			return err
		}
		for _, e := range entries {
			rel := filepath.Join(parent, e.Name())
			if !e.IsDir() || strings.EqualFold(rel, "usr") || strings.EqualFold(rel, bin) {
				continue
			}
			if err := platform.Junction(filepath.Join(root, rel), filepath.Join(dst, rel)); err != nil {
				return err
			}
		}
	}

	from := filepath.Join(root, bin)
	return filepath.WalkDir(from, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(dst, rel), 0o700)
		}
		return copyFile(path, filepath.Join(dst, rel))
	})
}

func copyFile(from, to string) error {
	src, err := os.Open(from)
	if err != nil {
		return err
	}
	defer src.Close()
	dst, err := os.OpenFile(to, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o700)
	if err != nil {
		return err
	}
	if _, err := io.Copy(dst, src); err != nil {
		_ = dst.Close()
		return err
	}

	return dst.Close()
}

// shareMsys makes the directory of kernel objects for git's programs, which
// only the account and the user can use.
func shareMsys(git sandboxGit, sandbox string) (windows.Handle, error) {
	id, err := msysID(git.msys())
	if err != nil {
		return 0, err
	}
	var session uint32
	if err := windows.ProcessIdToSessionId(windows.GetCurrentProcessId(), &session); err != nil {
		return 0, err
	}
	name, err := windows.NewNTUnicodeString(fmt.Sprintf(`\Sessions\BNOLINKS\%d\%s-%016x`, session, id, msysKey(git.msys())))
	if err != nil {
		return 0, err
	}

	user, err := currentUser()
	if err != nil {
		return 0, err
	}
	const useDirectory = 0xf | windows.READ_CONTROL // query, traverse, create objects and directories
	sd, err := windows.SecurityDescriptorFromString(fmt.Sprintf("D:P(A;;GA;;;%s)(A;;GA;;;SY)(A;;0x%x;;;%s)%s", user, uint32(useDirectory), sandbox, lowLabel))
	if err != nil {
		return 0, err
	}
	attrs := windows.OBJECT_ATTRIBUTES{ObjectName: name, Attributes: windows.OBJ_CASE_INSENSITIVE | windows.OBJ_OPENIF, SecurityDescriptor: sd}
	attrs.Length = uint32(unsafe.Sizeof(attrs))
	var dir windows.Handle
	status, _, _ := procCreateDirectoryObject.Call(uintptr(unsafe.Pointer(&dir)), useDirectory, uintptr(unsafe.Pointer(&attrs)))
	if s := windows.NTStatus(uint32(status)); s != 0 && s != windows.STATUS_OBJECT_NAME_EXISTS {
		return 0, fmt.Errorf("creating %s: %w", name, s)
	}

	return dir, nil
}

var msysIDs = regexp.MustCompile(`msys-2\.0S\d+`)

// msysID is the part of the directory's name that says which version of the
// memory's layout dll uses.
func msysID(dll string) (string, error) {
	data, err := os.ReadFile(dll)
	if err != nil {
		return "", err
	}
	id := msysIDs.Find(data)
	if id == nil {
		return "", fmt.Errorf("%s is not the msys-2.0.dll that Git for Windows comes with", dll)
	}

	return string(bytes.Clone(id)), nil
}

// msysKey is the part that says where dll is: the hash that msys-2.0.dll
// makes of its own path.
func msysKey(dll string) uint64 {
	var hash uint64
	path, _ := windows.UTF16FromString(`\??\` + dll)
	for _, c := range path[:len(path)-1] {
		upper, _, _ := procUpcaseUnicodeChar.Call(uintptr(c))
		hash = uint64(uint16(upper)) + hash<<6 + hash<<16 - hash
	}

	return hash
}
