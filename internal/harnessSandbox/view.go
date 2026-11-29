package harnessSandbox

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/mattthew/optine/internal/harnessPermissions"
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
	if abs == "/" {
		return os.Lstat(abs)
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

	resolved := "/"
	rest := splitPath(abs)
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

		if fi.Mode()&fs.ModeSymlink == 0 {
			if len(rest) > 0 && !fi.IsDir() {
				return "", &fs.PathError{Op: "lstat", Path: next, Err: syscall.ENOTDIR}
			}
			resolved = next
			continue
		}

		if links++; links > 255 {
			return "", &fs.PathError{Op: "lstat", Path: path, Err: syscall.ELOOP}
		}
		target, err := os.Readlink(host)
		if err != nil {
			return "", err
		}
		if filepath.IsAbs(target) {
			resolved = "/"
		}
		rest = append(splitPath(target), rest...)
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
			case err == nil && isWhiteout(fi):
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

// errnoOf digs the syscall errno out of err, so os.IsNotExist keeps working
// on the errors the view returns.
func errnoOf(err error) error {
	var errno syscall.Errno
	if errors.As(err, &errno) {
		return errno
	}

	return err
}
