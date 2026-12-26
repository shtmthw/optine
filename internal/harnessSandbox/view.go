package harnessSandbox

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/shtmthw/optine/internal/harnessPermissions"
	"github.com/shtmthw/optine/internal/platform"
)

// view is the workspace as sandboxed bash sees it: upper (B) layered over
// root (A) with overlayfs's rules, read from the host while nothing is
// mounted. A whiteout in B hides A's entry, an opaque directory in B hides
// everything of A below it, and a B entry that is not a directory hides A's
// directory of the same name. Paths outside root are the host's.
type view struct{ root, upper string }

// FS returns the sandbox view for the classifier and the file-tool policies.
func (sb *Sandbox) FS() harnessPermissions.FS {
	return view{root: sb.Root, upper: sb.Upper}
}

func (v view) Lstat(name string) (fs.FileInfo, error) {
	abs, err := filepath.Abs(name)
	if err != nil {
		return nil, err
	}
	if filepath.Dir(abs) == abs { // the root of the filesystem or drive
		return os.Lstat(abs)
	}
	if platform.IsDevice(abs) {
		return nil, &fs.PathError{Op: "lstat", Path: name, Err: syscall.ENOENT}
	}

	parent, err := v.EvalSymlinks(filepath.Dir(abs))
	if err != nil {
		return nil, &fs.PathError{Op: "lstat", Path: name, Err: errnoOf(err)}
	}

	host, err := v.hostPath(filepath.Join(parent, filepath.Base(abs)))
	if err != nil {
		return nil, &fs.PathError{Op: "lstat", Path: name, Err: err}
	}

	return os.Lstat(host)
}

// EvalSymlinks resolves path component by component, following links the
// way the kernel would inside the sandbox. The result is a path in the view
// (under root, not under upper).
func (v view) EvalSymlinks(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}

	if platform.IsDevice(abs) {
		return "", &fs.PathError{Op: "lstat", Path: path, Err: syscall.ENOENT}
	}

	resolved, rest := splitVolume(abs)
	links := 0

	for len(rest) > 0 {
		c := rest[0]
		rest = rest[1:]

		switch c {
		case "", ".":
			continue
		case "..":
			resolved = filepath.Dir(resolved)
			continue
		}

		next := filepath.Join(resolved, c)
		host, err := v.hostPath(next)
		if err != nil {
			return "", &fs.PathError{Op: "lstat", Path: next, Err: err}
		}
		fi, err := os.Lstat(host)
		if err != nil {
			return "", &fs.PathError{Op: "lstat", Path: next, Err: errnoOf(err)}
		}

		if !platform.IsLink(host, fi) {
			if len(rest) > 0 && !fi.IsDir() {
				return "", &fs.PathError{Op: "lstat", Path: next, Err: syscall.ENOTDIR}
			}
			resolved = asOnDisk(next, host)
			continue
		}

		if links++; links > 255 {
			return "", &fs.PathError{Op: "lstat", Path: path, Err: syscall.ELOOP}
		}
		target, err := os.Readlink(host)
		if err != nil {
			return "", err
		}
		more := splitPath(target)
		if filepath.IsAbs(target) {
			resolved, more = splitVolume(target)
		}
		rest = append(more, rest...)
	}

	return resolved, nil
}

// hostPath returns where the entry at abs lives on the host: in upper, in
// root, or (outside the workspace) at abs itself. Every parent of abs must
// already be resolved, i.e. a directory in the view. Inside the workspace a
// hidden or missing entry is ENOENT.
func (v view) hostPath(abs string) (string, error) {
	rel, ok := insideRel(v.root, abs)
	if !ok || rel == "." {
		return abs, nil
	}

	parts := strings.Split(rel, string(filepath.Separator))
	inUpper, inLower := true, true

	for i := range parts {
		sub := filepath.Join(parts[:i+1]...)
		last := i == len(parts)-1

		if inUpper {
			b := filepath.Join(v.upper, sub)
			fi, err := os.Lstat(b)
			switch {
			case err == nil && isWhiteout(b, fi):
				return "", syscall.ENOENT
			case err == nil && last:
				return b, nil
			case err == nil && fi.IsDir():
				if isOpaque(b) {
					inLower = false
				}
			case err == nil:
				return "", syscall.ENOTDIR // a staged file sits where a directory is needed
			case errors.Is(err, fs.ErrNotExist):
				inUpper = false
			default:
				return "", errnoOf(err)
			}
		}

		if !inLower {
			if !inUpper {
				return "", syscall.ENOENT
			}
			continue
		}

		a := filepath.Join(v.root, sub)
		if last {
			if _, err := os.Lstat(a); err != nil {
				return "", errnoOf(err)
			}
			return a, nil
		}
		fi, err := os.Lstat(a)
		switch {
		case err == nil && fi.IsDir():
		case inUpper:
			inLower = false // B's directory replaces whatever A has here
		case err == nil:
			return "", syscall.ENOTDIR
		default:
			return "", errnoOf(err)
		}
	}

	return "", syscall.ENOENT
}

// insideRel returns abs relative to root when abs is root or below it.
func insideRel(root, abs string) (string, bool) {
	if !harnessPermissions.InsideRoot(root, abs) {
		return "", false
	}
	rel, err := filepath.Rel(root, abs)

	return rel, err == nil
}

func splitPath(p string) []string {
	return strings.Split(filepath.ToSlash(p), "/")
}

// splitVolume splits an absolute path into the root of its filesystem ("/",
// or a drive's such as C:\) and the elements below it.
func splitVolume(abs string) (root string, rest []string) {
	vol := filepath.VolumeName(abs)

	return vol + string(filepath.Separator), splitPath(abs[len(vol):])
}

// asOnDisk returns next, a resolved path in the view whose entry lives at
// host, with the entry's name as it is on disk. Windows opens a file by a
// name in another case or its short 8.3 form too, and every later check
// compares names.
func asOnDisk(next, host string) string {
	if !platform.BackslashPaths {
		return next
	}
	real, err := platform.EvalSymlinks(host)
	if err != nil {
		return next
	}
	if next == host {
		return real
	}

	return filepath.Join(filepath.Dir(next), filepath.Base(real))
}

// errnoOf digs the syscall errno out of err, so os.IsNotExist keeps working
// on the errors the view returns.
func errnoOf(err error) error {
	var errno syscall.Errno
	if errors.As(err, &errno) {
		return errno
	}

	return err
}

// list calls fn for every entry of the workspace in the view, parents before
// their contents. rel is its workspace-relative path, host where it lives: in
// upper or in root. Entries that vanish or cannot be read on the way are
// left out, and a directory that cannot be listed counts as empty.
func (v view) list(fn func(rel, host string, fi fs.FileInfo) error) error {
	return v.listDir(".", v.root, v.upper, fn)
}

// listDir lists the directory rel. lower and upper are where A and B have it,
// "" when they do not or their version is hidden.
func (v view) listDir(rel, lower, upper string, fn func(rel, host string, fi fs.FileInfo) error) error {
	hidden := map[string]bool{} // names of A that B has an entry for

	visit := func(dir, name string, fi fs.FileInfo, lower, upper string) error {
		sub := filepath.Join(rel, name)
		if err := fn(sub, filepath.Join(dir, name), fi); err != nil {
			return err
		}
		if !fi.IsDir() {
			return nil
		}

		return v.listDir(sub, lower, upper, fn)
	}

	if upper != "" {
		entries, err := os.ReadDir(upper)
		if err != nil {
			return err // B is optine's own; an unreadable B is an error
		}
		for _, e := range entries {
			fi, err := e.Info()
			if err != nil {
				return err
			}
			b := filepath.Join(upper, e.Name())
			hidden[platform.FoldName(e.Name())] = true
			if isWhiteout(b, fi) {
				continue
			}

			below := ""
			if lower != "" && fi.IsDir() && !isOpaque(b) {
				a := filepath.Join(lower, e.Name())
				if ai, err := os.Lstat(a); err == nil && ai.IsDir() {
					below = a
				}
			}
			if err := visit(upper, e.Name(), fi, below, b); err != nil {
				return err
			}
		}
	}

	if lower == "" {
		return nil
	}
	entries, _ := os.ReadDir(lower)
	for _, e := range entries {
		if hidden[platform.FoldName(e.Name())] {
			continue
		}
		fi, err := e.Info()
		if err != nil {
			continue
		}
		if err := visit(lower, e.Name(), fi, filepath.Join(lower, e.Name()), ""); err != nil {
			return err
		}
	}

	return nil
}

// isLink reports whether the view's entry at abs, which Lstat described as
// fi, leads elsewhere.
func (sb *Sandbox) isLink(abs string, fi fs.FileInfo) bool {
	host, err := sb.FS().(view).hostPath(abs)

	return err != nil || platform.IsLink(host, fi)
}
