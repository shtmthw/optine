package harnessSandbox

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/shtmthw/optine/internal/harnessPermissions"
	"github.com/shtmthw/optine/internal/platform"
)

// Secure Mode rules for read_file, write_file and edit_file, so the tools are
// no way around the sandbox: they read what sandboxed bash can read, and they
// write only into B, the way overlayfs would.

// CheckRead refuses a read_file target that sandboxed bash could not read.
// It runs before the read policy, so the user is never asked about a path
// that would be refused anyway.
func (sb *Sandbox) CheckRead(modelPath string) error {
	abs, err := filepath.Abs(modelPath)
	if err != nil {
		return err
	}
	if err := sb.noLinks(sb.fromRoot(abs)); err != nil {
		return fmt.Errorf("read_file %q: %w", modelPath, err)
	}

	resolved, err := sb.FS().EvalSymlinks(abs)
	if err != nil {
		return nil // the policy reports the missing path itself
	}
	if !sb.readable(resolved) {
		return fmt.Errorf("read_file %q: Secure Mode reads only what sandboxed bash can read: the workspace, the system dirs and the configured read-only paths", modelPath)
	}

	return nil
}

// CheckWrite refuses a write_file or edit_file target outside the workspace
// or reached through a symlink. tool names the caller in the error.
func (sb *Sandbox) CheckWrite(tool, modelPath string) error {
	abs, err := filepath.Abs(modelPath)
	if err != nil {
		return err
	}
	abs = sb.fromRoot(abs)
	if rel, ok := insideRel(sb.Root, abs); !ok || rel == "." {
		return fmt.Errorf("%s %q: Secure Mode writes only inside the workspace %s; the change is staged for your review", tool, modelPath, sb.Root)
	}
	if err := sb.noLinks(abs); err != nil {
		return fmt.Errorf("%s %q: %w", tool, modelPath, err)
	}

	return nil
}

// fromRoot writes abs as a path below Root when it leads into the workspace by
// another name: optine can have been started through a link to it, or on
// Windows through a short 8.3 name. Links below that are left alone.
func (sb *Sandbox) fromRoot(abs string) string {
	if harnessPermissions.InsideRoot(sb.Root, abs) {
		return abs
	}

	dir, rest := splitVolume(abs)
	for i, part := range rest {
		dir = filepath.Join(dir, part)
		if real, err := platform.EvalSymlinks(dir); err != nil {
			return abs
		} else if real == sb.Root {
			return filepath.Join(append([]string{sb.Root}, rest[i+1:]...)...)
		}
	}

	return abs
}

// Read runs fn on the host file holding realPath, a resolved path the read
// policy approved: B's copy when there is one, A's otherwise.
func (sb *Sandbox) Read(realPath string, fn func(host string) (string, error)) (string, error) {
	sb.mu.Lock()
	defer sb.mu.Unlock()

	if _, ok := insideRel(sb.Root, realPath); !ok {
		return fn(realPath)
	}
	host, err := sb.FS().(view).hostPath(realPath)
	if err != nil {
		return "", fmt.Errorf("reading file %q: %w", realPath, &fs.PathError{Op: "open", Path: realPath, Err: err})
	}

	return fn(host)
}

// Stage runs fn on where realPath lives in B, with the parents B needs
// created first. With copyUp the file is first copied from A into B,
// keeping its mode, unless B already has it, and the copy is removed again
// when fn fails; without, a whiteout at the target (a deleted file) is
// removed so a new file can take its place. lock is a lock file for fn
// outside B. realPath must be a resolved path inside the workspace that a
// policy approved.
func (sb *Sandbox) Stage(realPath string, copyUp bool, fn func(staged, lock string) (string, error)) (string, error) {
	sb.mu.Lock()
	defer sb.mu.Unlock()

	rel, ok := insideRel(sb.Root, realPath)
	if !ok || rel == "." {
		return "", fmt.Errorf("%q is not inside the workspace %s", realPath, sb.Root)
	}

	if err := sb.stageParents(rel); err != nil {
		return "", err
	}
	staged := filepath.Join(sb.Upper, rel)

	copied := false
	if copyUp {
		var err error
		if copied, err = sb.copyUp(realPath, staged); err != nil {
			return "", err
		}
	} else if fi, err := os.Lstat(staged); err == nil && isWhiteout(staged, fi) {
		if err := os.Remove(staged); err != nil {
			return "", err
		}
	}

	lockDir := filepath.Join(sb.Dir, "locks")
	if err := os.MkdirAll(lockDir, 0o700); err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(rel))
	lock := filepath.Join(lockDir, hex.EncodeToString(sum[:8])+".lock")

	out, err := fn(staged, lock)
	if err != nil && copied {
		_ = os.Remove(staged) // an edit that failed stages nothing
	}

	return out, err
}

// stageParents makes every parent of rel a directory in B, as overlayfs
// does on copy-up: a directory A has is created with A's mode, and one that
// replaces a deleted entry (a whiteout) becomes opaque, so A's old contents
// stay hidden.
func (sb *Sandbox) stageParents(rel string) error {
	parts := strings.Split(rel, string(filepath.Separator))
	v := sb.FS().(view)

	for i := 1; i < len(parts); i++ {
		sub := filepath.Join(parts[:i]...)
		b := filepath.Join(sb.Upper, sub)

		host, err := v.hostPath(filepath.Join(sb.Root, sub))
		switch {
		case err == nil:
			fi, err := os.Lstat(host)
			if err != nil {
				return err
			}
			if !fi.IsDir() {
				return fmt.Errorf("%s is not a directory", filepath.Join(sb.Root, sub))
			}
			if host != b {
				err := inWritable(filepath.Dir(b), func() error { return os.Mkdir(b, fi.Mode().Perm()) })
				if err != nil && !errors.Is(err, fs.ErrExist) {
					return err
				}
			}

		case errors.Is(err, syscall.ENOTDIR): // on Windows also an ErrNotExist
			return fmt.Errorf("%s: %w", filepath.Join(sb.Root, sub), err)

		case errors.Is(err, fs.ErrNotExist):
			whiteout := false
			if fi, err := os.Lstat(b); err == nil && isWhiteout(b, fi) {
				if err := os.Remove(b); err != nil {
					return err
				}
				whiteout = true
			}
			if err := os.Mkdir(b, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
				return err
			}
			if whiteout {
				if err := setOpaque(b); err != nil {
					return err
				}
			}

		default:
			return fmt.Errorf("%s: %w", filepath.Join(sb.Root, sub), err)
		}
	}

	return nil
}

// copyUp copies the regular file that realPath shows into staged, keeping
// its mode, unless staged already is that file. It reports whether it
// copied.
func (sb *Sandbox) copyUp(realPath, staged string) (bool, error) {
	host, err := sb.FS().(view).hostPath(realPath)
	if err != nil {
		return false, &fs.PathError{Op: "open", Path: realPath, Err: err}
	}
	if host == staged {
		return false, nil
	}

	fi, err := os.Lstat(host)
	if err != nil {
		return false, err
	}
	if !fi.Mode().IsRegular() {
		return false, fmt.Errorf("%s is not a regular file", realPath)
	}

	src, err := os.Open(host)
	if err != nil {
		return false, err
	}
	defer src.Close()

	tmp, err := os.CreateTemp(filepath.Dir(staged), ".copyup-*")
	if err != nil {
		return false, err
	}
	defer os.Remove(tmp.Name())

	if _, err := io.Copy(tmp, src); err != nil {
		tmp.Close()
		return false, err
	}
	if err := tmp.Chmod(fi.Mode().Perm()); err != nil {
		tmp.Close()
		return false, err
	}
	if err := tmp.Close(); err != nil {
		return false, err
	}

	return true, os.Rename(tmp.Name(), staged)
}

// noLinks refuses abs when a component inside the workspace is a symlink in
// the sandbox view. File tools do not follow links in Secure Mode; bash, in
// the sandbox, can.
func (sb *Sandbox) noLinks(abs string) error {
	rel, ok := insideRel(sb.Root, abs)
	if !ok || rel == "." {
		return nil
	}

	cur := sb.Root
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		cur = filepath.Join(cur, part)
		fi, err := sb.FS().Lstat(cur)
		if err != nil {
			return nil // missing from here on, nothing to follow
		}
		if sb.isLink(cur, fi) {
			return fmt.Errorf("%s is a symlink; Secure Mode file tools do not follow links, use bash (it runs in the sandbox) to work through it", cur)
		}
	}

	return nil
}

// readable reports whether sandboxed bash could read the resolved path p:
// the workspace view, the system dirs and /etc entries mounted read-only,
// the configured read-only paths, and the saved tool output the harness
// hands the model anyway.
func (sb *Sandbox) readable(p string) bool {
	if harnessPermissions.InsideRoot(sb.Root, p) || harnessPermissions.InsideSavedToolOutput(p) {
		return true
	}

	var roots []string
	for _, d := range systemPaths() {
		roots = append(roots, d)
		if real, err := platform.EvalSymlinks(d); err == nil {
			roots = append(roots, real)
		}
	}
	roots = append(roots, sb.ReadOnly...)

	for _, r := range roots {
		if harnessPermissions.InsideRoot(r, p) {
			return true
		}
	}

	return false
}

// The functions below stage one change in B the way overlayfs would when
// sandboxed bash makes it. The caller holds sb.mu.

// stageDeletion makes the view have nothing at rel.
func (sb *Sandbox) stageDeletion(rel string) error {
	b := filepath.Join(sb.Upper, rel)
	if _, err := os.Lstat(b); err == nil {
		if err := inWritable(filepath.Dir(b), func() error { return removeTree(b) }); err != nil {
			return err
		}
	}
	if _, err := sb.FS().(view).hostPath(filepath.Join(sb.Root, rel)); err != nil {
		return nil // the workspace has nothing there to hide
	}
	if err := sb.stageParents(rel); err != nil {
		return err
	}

	return inWritable(filepath.Dir(b), func() error { return makeWhiteout(b) })
}

// stageDir makes rel a directory with mode perm. was says that the view
// already had a directory there; a new one hides what the workspace has under
// that name.
func (sb *Sandbox) stageDir(rel string, perm fs.FileMode, was bool) error {
	if err := sb.stageParents(rel); err != nil {
		return err
	}
	b := filepath.Join(sb.Upper, rel)

	return inWritable(filepath.Dir(b), func() error {
		fi, err := os.Lstat(b)
		if err == nil && !fi.IsDir() {
			if err := os.Remove(b); err != nil {
				return err
			}
			err = fs.ErrNotExist
		}
		if err != nil {
			if err := os.Mkdir(b, 0o700); err != nil {
				return err
			}
			if ai, err := sb.lstatA(rel); err == nil && ai.IsDir() && !was {
				if err := setOpaque(b); err != nil {
					return err
				}
			}
		}

		return os.Chmod(b, perm)
	})
}

// stageLink makes rel a link to target.
func (sb *Sandbox) stageLink(rel, target string) error {
	return sb.stageNew(rel, func(b string) error { return platform.Symlink(target, b) })
}

// stageFile makes rel a file with the bytes of src, and the mode and time of
// fi.
func (sb *Sandbox) stageFile(rel string, src io.Reader, fi fs.FileInfo) error {
	return sb.stageNew(rel, func(b string) error {
		f, err := os.OpenFile(b, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		if _, err := io.Copy(f, src); err != nil {
			_ = f.Close()
			return err
		}
		if err := f.Close(); err != nil {
			return err
		}
		if err := os.Chtimes(b, fi.ModTime(), fi.ModTime()); err != nil {
			return err
		}

		return os.Chmod(b, mode(fi))
	})
}

// stageNew has create make rel in B, in place of what B has there.
func (sb *Sandbox) stageNew(rel string, create func(b string) error) error {
	if err := sb.stageParents(rel); err != nil {
		return err
	}
	b := filepath.Join(sb.Upper, rel)

	return inWritable(filepath.Dir(b), func() error {
		if _, err := os.Lstat(b); err == nil {
			if err := removeTree(b); err != nil {
				return err
			}
		}

		return create(b)
	})
}

// inWritable runs fn, which changes entries of the directory dir of B, with
// dir writable. A staged directory has the mode the agent gave it.
func inWritable(dir string, fn func() error) error {
	fi, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if fi.Mode().Perm()&0o300 != 0o300 {
		if err := os.Chmod(dir, fi.Mode().Perm()|0o700); err != nil {
			return err
		}
		defer func() { _ = os.Chmod(dir, mode(fi)) }()
	}

	return fn()
}
