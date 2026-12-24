package platform

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/sys/windows"
)

// BackslashPaths is whether a backslash separates path elements.
const BackslashPaths = true

// bashColon is the character Git Bash stores for a colon in a file name,
// which Windows does not allow. It never opens an alternate data stream.
const bashColon = "\uf03a"

// BashPath maps a path as typed in bash, in the host directory dir, to the
// host path bash opens for it:
//
//	C:/x, C:\x       C:\x
//	/c/x             C:\x
//	/tmp/x           %TEMP%\x
//	/usr/x           <Git>\usr\x
//	x, ../x          relative to dir
//
// It fails for paths whose meaning depends on more than that, and for network
// paths: just looking at \\server\share sends the user's credentials there.
func BashPath(dir, p string) (string, error) {
	slashed := filepath.ToSlash(p)

	switch {
	case strings.HasPrefix(slashed, "//"):
		return networkPath(dir, p)

	case isDrivePath(p):
		if len(p) < 3 || slashed[2] != '/' {
			return "", fmt.Errorf("%q is relative to a drive; write Windows paths with forward slashes (C:/dir/file) or in single quotes", p)
		}
		return p[:2] + strings.ReplaceAll(filepath.Clean(p[2:]), ":", bashColon), nil

	case strings.HasPrefix(p, `\`): // the root of dir's drive
		return filepath.VolumeName(dir) + strings.ReplaceAll(filepath.Clean(p), ":", bashColon), nil

	case strings.HasPrefix(p, "/"):
		return fromBash(path.Clean(p))
	}

	p = strings.ReplaceAll(p, ":", bashColon)
	if !slices.Contains(strings.Split(slashed, "/"), "..") {
		return filepath.Join(dir, p), nil
	}

	// .. can climb out of the drive into bash's own root, where /c and /d are
	// siblings, so resolve it there.
	if strings.Contains(p, `\`) {
		return "", fmt.Errorf("%q mixes backslashes and ..; write it with forward slashes", p)
	}
	root, err := toBash(dir)
	if err != nil {
		return "", err
	}
	return fromBash(path.Join(root, p))
}

// ToolPath checks and maps a path the model gave to a file tool. It takes
// Windows paths, and the ones bash prints (/c/dir/file).
func ToolPath(p string) (string, error) {
	mapped := p
	var err error
	switch slashed := filepath.ToSlash(p); {
	case strings.HasPrefix(slashed, "//"):
		dir, wdErr := os.Getwd()
		if wdErr != nil {
			return "", wdErr
		}
		mapped, err = networkPath(dir, p)
	case strings.HasPrefix(p, "/"):
		mapped, err = fromBash(path.Clean(p))
	case isDrivePath(p) && (len(p) < 3 || slashed[2] != '/'):
		err = fmt.Errorf("%q is relative to a drive, write the full path (C:/dir/file)", p)
	}
	if err != nil {
		return "", err
	}

	if IsDevice(mapped) || strings.Contains(mapped[len(filepath.VolumeName(mapped)):], ":") {
		return "", fmt.Errorf("%q is not a file name on Windows: it names a device or an alternate data stream", p)
	}

	return mapped, nil
}

func isDrivePath(p string) bool {
	return len(p) >= 2 && p[1] == ':' && isLetter(p[0])
}

func isLetter(c byte) bool { return c|0x20 >= 'a' && c|0x20 <= 'z' }

// networkPath allows p only on the share that dir is on itself.
func networkPath(dir, p string) (string, error) {
	p = filepath.Clean(p)
	if vol := filepath.VolumeName(p); len(vol) > 2 && strings.EqualFold(vol, filepath.VolumeName(dir)) {
		return p, nil
	}

	return "", fmt.Errorf("%q is a network or device path, which is not supported", p)
}

// fromBash returns the host path of an absolute, clean Git Bash path, by the
// mounts Git for Windows sets up.
func fromBash(p string) (string, error) {
	p = strings.ReplaceAll(p, ":", bashColon)

	if len(p) == 2 && isLetter(p[1]) {
		p += "/"
	}
	if len(p) > 2 && isLetter(p[1]) && p[2] == '/' {
		return strings.ToUpper(p[1:2]) + ":" + filepath.FromSlash(p[2:]), nil
	}
	if rest, ok := strings.CutPrefix(p+"/", "/tmp/"); ok {
		return filepath.Join(os.TempDir(), rest), nil
	}

	root, err := gitRoot()
	if err != nil {
		return "", fmt.Errorf("%q: %w", p, err)
	}
	if rest, ok := strings.CutPrefix(p+"/", "/bin/"); ok {
		return filepath.Join(root, "usr", "bin", rest), nil
	}

	return filepath.Join(root, p), nil
}

// toBash is the inverse of fromBash for the resolved directory dir.
func toBash(dir string) (string, error) {
	if temp, err := EvalSymlinks(os.TempDir()); err == nil {
		if rel, ok := inside(temp, dir); ok {
			return path.Join("/tmp", filepath.ToSlash(rel)), nil
		}
	}
	if root, err := gitRoot(); err == nil {
		if rel, ok := inside(root, dir); ok {
			return path.Join("/", filepath.ToSlash(rel)), nil
		}
	}
	if !isDrivePath(dir) {
		return "", errors.New("paths with .. are not supported in a workspace on a network share")
	}

	return "/" + strings.ToLower(dir[:1]) + filepath.ToSlash(dir[2:]), nil
}

func inside(root, dir string) (string, bool) {
	rel, err := filepath.Rel(root, dir)
	return rel, err == nil && filepath.IsLocal(rel)
}

// IsDevice reports whether path names a device in every directory, as
// C:\work\nul and C:\work\con.txt do.
func IsDevice(path string) bool {
	rest := filepath.ToSlash(path[len(filepath.VolumeName(path)):])
	for _, elem := range strings.Split(rest, "/") {
		if elem != "" && elem != ".." && !strings.Contains(elem, ":") && !filepath.IsLocal(elem) {
			return true
		}
	}

	return false
}

// EvalSymlinks returns path with every link in it resolved. It asks Windows
// for the final path, because filepath.EvalSymlinks leaves directory
// junctions alone, and anyone can create one that leads out of the workspace.
// The result also has the names as they are on disk: full, not the short
// 8.3 form, and in their real case.
func EvalSymlinks(path string) (string, error) {
	fail := func(err error) (string, error) {
		return "", &fs.PathError{Op: "resolve", Path: path, Err: err}
	}

	if IsDevice(path) {
		return fail(fs.ErrNotExist)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	name, err := windows.UTF16PtrFromString(longPath(abs))
	if err != nil {
		return fail(err)
	}
	const share = windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE | windows.FILE_SHARE_DELETE
	h, err := windows.CreateFile(name, 0, share, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return fail(err)
	}
	defer windows.CloseHandle(h)

	buf := make([]uint16, windows.MAX_PATH)
	for {
		n, err := windows.GetFinalPathNameByHandle(h, &buf[0], uint32(len(buf)), 0)
		if err != nil {
			return evalWithoutJunctions(abs)
		}
		if int(n) < len(buf) {
			return shortPath(windows.UTF16ToString(buf[:n])), nil
		}
		buf = make([]uint16, n+1)
	}
}

// evalWithoutJunctions is EvalSymlinks for volumes that cannot report a final
// path, which some RAM disk and container volume drivers cannot. It resolves
// symlinks, and refuses paths through a junction.
func evalWithoutJunctions(path string) (string, error) {
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	for cur := real; ; cur = filepath.Dir(cur) {
		if fi, err := os.Lstat(cur); err == nil && IsLink(cur, fi) {
			return "", &fs.PathError{Op: "resolve", Path: path, Err: fmt.Errorf("cannot tell where the junction %s leads", cur)}
		}
		if filepath.Dir(cur) == cur {
			return real, nil
		}
	}
}

// longPath adds the prefix that lifts the 260 character limit; shortPath
// takes it off again.
func longPath(p string) string {
	switch {
	case len(p) < windows.MAX_PATH-12 || strings.HasPrefix(p, `\\?\`):
		return p
	case strings.HasPrefix(p, `\\`):
		return `\\?\UNC` + p[1:]
	}

	return `\\?\` + p
}

func shortPath(p string) string {
	if rest, ok := strings.CutPrefix(p, `\\?\UNC\`); ok {
		return `\\` + rest
	}

	return strings.TrimPrefix(p, `\\?\`)
}

// IsLink reports whether path, which Lstat described as fi, leads elsewhere:
// a symlink or a directory junction. Other reparse points, such as OneDrive's
// placeholders, are ordinary files.
func IsLink(path string, fi fs.FileInfo) bool {
	if fi.Mode()&fs.ModeSymlink != 0 {
		return true
	}
	if fi.Mode()&fs.ModeIrregular == 0 {
		return false
	}
	_, err := os.Readlink(path)

	return err == nil
}

// LinkCount returns how many names the file at path has. fi is from Lstat.
func LinkCount(path string, _ fs.FileInfo) (uint64, bool) {
	f, err := os.Open(path)
	if err != nil {
		return 0, false
	}
	defer f.Close()

	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(f.Fd()), &info); err != nil {
		return 0, false
	}

	return uint64(info.NumberOfLinks), true
}
