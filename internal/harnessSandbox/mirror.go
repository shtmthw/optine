package harnessSandbox

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"

	"github.com/shtmthw/optine/internal/platform"
)

// mirror is a private copy of the sandbox view (B over A) for bash to work
// in, where no overlay can be mounted: macOS and Windows. Before a command,
// sync brings the copy up to date with the view; after it, harvest stages
// what the command changed in B, the way overlayfs would have. Everything
// else in this package only ever reads and writes B.
//
// The sandbox writes the copy freely, so nothing in it is trusted: every
// access goes through os.Root, which refuses to follow a link out of it.
type mirror struct {
	run   string            // this process's private dir, see newRunDir
	tree  string            // the copy of the workspace, in run
	lock  *os.File          // held while the process lives, see newRunDir
	known map[string]synced // the copy as the last sync or harvest left it
	paths pathMap           // workspace paths to their place in run
}

// synced is one entry of the copy that matches the view.
type synced struct {
	src      string // the host path it was copied from or staged to
	from, at stamp  // src and the copy when they matched
}

// stamp is what tells a changed entry from an unchanged one without reading
// it. For a directory it is only the mode: its contents are entries too.
type stamp struct {
	mode        fs.FileMode
	size, mtime int64
	ctime       int64
	inode       uint64
}

func stampOf(fi fs.FileInfo) stamp {
	if fi.IsDir() {
		return stamp{mode: fi.Mode()}
	}
	ctime, inode := changeStamp(fi)

	return stamp{mode: fi.Mode(), size: fi.Size(), mtime: fi.ModTime().UnixNano(), ctime: ctime, inode: inode}
}

const lockName = "lock"

// runDirPrefix starts the name of every run dir.
const runDirPrefix = "optine-run-"

// newRunDir makes a private dir for this process in base, and removes the
// ones of processes that are gone. A process holds the lock file in its dir
// for as long as it lives, so a dir whose lock can be taken has no owner.
func newRunDir(base string) (dir string, lock *os.File, err error) {
	stale, _ := filepath.Glob(filepath.Join(base, runDirPrefix+"*"))
	for _, d := range stale {
		f, err := os.OpenFile(filepath.Join(d, lockName), os.O_RDWR, 0)
		if err != nil {
			continue
		}
		err = platform.TryLock(f)
		_ = f.Close()
		if err == nil {
			removeRunDir(d)
		}
	}

	dir, err = os.MkdirTemp(base, runDirPrefix)
	if err != nil {
		return "", nil, err
	}
	if dir, err = platform.EvalSymlinks(dir); err != nil {
		return "", nil, err
	}
	lock, err = os.OpenFile(filepath.Join(dir, lockName), os.O_RDWR|os.O_CREATE, 0o600)
	if err == nil {
		err = platform.TryLock(lock)
	}
	if err != nil {
		_ = os.RemoveAll(dir)
		return "", nil, err
	}

	return dir, lock, nil
}

// newMirror makes an empty copy for the workspace root in a new run dir in
// base. The copy has the workspace's own name, which tools show and use.
func newMirror(base, root string) (*mirror, error) {
	run, lock, err := newRunDir(base)
	if err != nil {
		return nil, err
	}

	m := &mirror{run: run, lock: lock, known: map[string]synced{}}
	m.tree = filepath.Join(run, "w", filepath.Base(root))
	if vol := filepath.VolumeName(root); root == vol+string(filepath.Separator) {
		m.tree = filepath.Join(run, "w", "workspace") // a whole drive
	}
	m.paths = newPathMap(root, m.tree, m.tmp(), platform.BackslashPaths)

	for _, d := range []string{m.tree, m.tmp(), m.home()} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			m.close()
			return nil, err
		}
	}

	return m, nil
}

// openWritable opens one of the run dir's own dirs, whatever permissions the
// sandbox left it with.
func openWritable(dir string) (*os.Root, error) {
	if err := os.Chmod(dir, 0o700); err != nil {
		return nil, err
	}

	return os.OpenRoot(dir)
}

func (m *mirror) tmp() string  { return filepath.Join(m.run, "tmp") }
func (m *mirror) home() string { return filepath.Join(m.run, "home") }

// close removes the run dir.
func (m *mirror) close() {
	_ = m.lock.Close()
	removeRunDir(m.run)
}

func removeRunDir(dir string) {
	if root, err := os.OpenRoot(dir); err == nil {
		for _, sub := range []string{"w", "tmp", "home"} {
			_ = removeIn(root, sub)
		}
		_ = root.Close()
	}
	_ = os.RemoveAll(dir)
}

// clearScratch empties the temp and home dirs, which last one command.
func (m *mirror) clearScratch() error {
	for _, d := range []string{m.tmp(), m.home()} {
		root, err := openWritable(d)
		if err != nil {
			return err
		}
		entries, err := readDirIn(root, ".")
		for _, e := range entries {
			err = errors.Join(err, removeIn(root, e.Name()))
		}
		_ = root.Close()
		if err != nil {
			return err
		}
	}

	return nil
}

// job is one entry of the view that sync has to bring into the copy.
type job struct {
	rel, host string
	fi        fs.FileInfo
}

// sync makes the copy equal the view. Only entries whose source changed since
// the last sync or harvest are written. skipped lists files that could not be
// read; the copy lacks them, and harvest does not take that for a deletion.
func (m *mirror) sync(ctx context.Context, v view) (skipped []string, err error) {
	root, err := openWritable(m.tree)
	if err != nil {
		return nil, err
	}
	defer root.Close()

	var dirs, files, links []job
	want := map[string]bool{}
	err = v.list(func(rel, host string, fi fs.FileInfo) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		j := job{rel, host, fi}
		switch {
		case platform.IsLink(host, fi):
			links = append(links, j)
		case fi.IsDir():
			dirs = append(dirs, j)
		case isFile(fi):
			files = append(files, j)
		default:
			return nil // a socket or fifo belongs to the processes using it
		}
		want[rel] = true
		return nil
	})
	if err != nil {
		return nil, err
	}

	u := unlocker{root: root, modes: map[string]fs.FileMode{}}

	// What the view no longer has goes first, so a name that changed only in
	// case is free again.
	for rel := range m.known {
		if want[rel] {
			continue
		}
		if parent := filepath.Dir(rel); parent == "." || want[parent] {
			if err := u.open(parent, m.known[parent].at.mode); err != nil {
				return nil, err
			}
			if err := removeIn(root, rel); err != nil {
				return nil, err
			}
		}
	}
	for rel := range m.known {
		if !want[rel] {
			delete(m.known, rel)
		}
	}

	for _, j := range dirs {
		if err := m.syncDir(u, j); err != nil {
			return nil, err
		}
	}

	// Links last: Windows has to know whether a link's target is a directory.
	for _, jobs := range [][]job{files, links} {
		var todo []job
		for _, j := range jobs {
			old, had := m.known[j.rel]
			if had && old.src == j.host && old.from == stampOf(j.fi) {
				continue
			}
			parent := filepath.Dir(j.rel)
			if err := u.open(parent, m.known[parent].at.mode); err != nil {
				return nil, err
			}
			todo = append(todo, j)
		}
		missing, err := m.copyAll(ctx, root, todo)
		if err != nil {
			return nil, err
		}
		skipped = append(skipped, missing...)
	}

	return skipped, u.restore()
}

// syncDir makes the copy's directory j.rel. Its final mode comes last, so a
// read-only directory can still be filled.
func (m *mirror) syncDir(u unlocker, j job) error {
	now := synced{src: j.host, from: stampOf(j.fi), at: stampOf(j.fi)}
	old, had := m.known[j.rel]
	if had && old.at.mode.IsDir() {
		if old.at.mode != now.at.mode {
			u.modes[j.rel] = j.fi.Mode()
		}
		m.known[j.rel] = now
		return nil
	}

	parent := filepath.Dir(j.rel)
	if err := u.open(parent, m.known[parent].at.mode); err != nil {
		return err
	}
	if had {
		if err := removeIn(u.root, j.rel); err != nil {
			return err
		}
	}
	if err := u.root.Mkdir(j.rel, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	u.modes[j.rel] = j.fi.Mode()
	m.known[j.rel] = now

	return nil
}

// copyAll copies files and links into the copy, several at once: opening a
// file is what takes the time, and a first sync opens every one.
func (m *mirror) copyAll(ctx context.Context, root *os.Root, todo []job) (skipped []string, err error) {
	var (
		mu    sync.Mutex
		wg    sync.WaitGroup
		queue = make(chan job)
	)

	work := func() {
		defer wg.Done()
		for j := range queue {
			mu.Lock()
			stop := err != nil
			_, had := m.known[j.rel]
			mu.Unlock()
			if stop {
				continue
			}

			at, copyErr := m.copyIn(root, j, had)

			mu.Lock()
			switch {
			case copyErr == nil:
				m.known[j.rel] = synced{src: j.host, from: stampOf(j.fi), at: at}
			case unreadable(copyErr):
				delete(m.known, j.rel)
				skipped = append(skipped, filepath.ToSlash(j.rel))
			case err == nil:
				err = fmt.Errorf("%s: %w", j.rel, copyErr)
			}
			mu.Unlock()
		}
	}
	for range max(4, runtime.NumCPU()) {
		wg.Add(1)
		go work()
	}
	for _, j := range todo {
		if ctx.Err() != nil {
			break
		}
		queue <- j
	}
	close(queue)
	wg.Wait()

	if err == nil {
		err = ctx.Err()
	}
	slices.Sort(skipped)

	return skipped, err
}

// copyIn copies one file or link into the copy and returns its stamp there.
// had is whether the copy has an older entry in its place.
func (m *mirror) copyIn(root *os.Root, j job, had bool) (stamp, error) {
	if had {
		if err := removeIn(root, j.rel); err != nil {
			return stamp{}, err
		}
	}

	if platform.IsLink(j.host, j.fi) {
		target, err := os.Readlink(j.host)
		if err != nil {
			return stamp{}, err
		}
		if err := symlinkIn(root, m.paths.toRun(target), j.rel); err != nil {
			return stamp{}, err
		}
		return stampIn(root, j.rel)
	}

	if !cloneIn(root, j.host, j.rel) {
		if err := writeIn(root, j.host, j.rel); err != nil {
			_ = root.Remove(j.rel)
			return stamp{}, err
		}
	}
	// Build tools compare times, so the copy keeps them. The mode comes last:
	// Windows changes nothing on a read-only file.
	if err := root.Chtimes(j.rel, j.fi.ModTime(), j.fi.ModTime()); err != nil {
		return stamp{}, err
	}
	if err := root.Chmod(j.rel, mode(j.fi)); err != nil {
		return stamp{}, err
	}

	return stampIn(root, j.rel)
}

func writeIn(root *os.Root, host, rel string) error {
	src, err := os.Open(host)
	if err != nil {
		return err
	}
	defer src.Close()

	dst, err := root.OpenFile(rel, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(dst, src); err != nil {
		_ = dst.Close()
		return err
	}

	return dst.Close()
}

func stampIn(root *os.Root, rel string) (stamp, error) {
	fi, err := root.Lstat(rel)
	if err != nil {
		return stamp{}, err
	}

	return stampOf(fi), nil
}

// removeIn removes rel and everything below it from root, also where there are
// directories without write permission and files that are locked.
func removeIn(root *os.Root, rel string) error {
	err := root.RemoveAll(rel)
	if err == nil || errors.Is(err, syscall.ENOTDIR) {
		return nil
	}
	unlock := func(rel string, fi fs.FileInfo) error {
		unlockIn(root, rel)
		if fi.IsDir() {
			_ = root.Chmod(rel, 0o700)
		}
		return nil
	}
	if fi, err := root.Lstat(rel); err == nil {
		_ = unlock(rel, fi)
	}
	_ = listIn(root, rel, unlock)

	return root.RemoveAll(rel)
}

// listIn calls fn for everything below the directory rel of root, parents
// before their contents. A directory the sandbox took its permissions from
// is made readable first.
func listIn(root *os.Root, rel string, fn func(rel string, fi fs.FileInfo) error) error {
	entries, err := readDirIn(root, rel)
	if errors.Is(err, fs.ErrPermission) {
		if err := root.Chmod(rel, 0o700); err != nil {
			return err
		}
		entries, err = readDirIn(root, rel)
	}
	if err != nil {
		return err
	}

	for _, e := range entries {
		sub := filepath.Join(rel, e.Name())
		fi, err := e.Info()
		if err != nil {
			continue // gone again
		}
		if err := fn(sub, fi); err != nil {
			return err
		}
		if fi.IsDir() {
			if err := listIn(root, sub, fn); err != nil {
				return err
			}
		}
	}

	return nil
}

func readDirIn(root *os.Root, rel string) ([]fs.DirEntry, error) {
	d, err := root.Open(rel)
	if err != nil {
		return nil, err
	}
	defer d.Close()

	return d.ReadDir(-1)
}

// unlocker lets sync change what is in read-only directories of the copy.
type unlocker struct {
	root  *os.Root
	modes map[string]fs.FileMode // the modes to set when everything is written
}

func (u unlocker) open(dir string, now fs.FileMode) error {
	if _, done := u.modes[dir]; done || dir == "." || now.Perm()&0o300 == 0o300 {
		return nil
	}
	u.modes[dir] = now

	return u.root.Chmod(dir, now.Perm()|0o700)
}

func (u unlocker) restore() error {
	dirs := make([]string, 0, len(u.modes))
	for d := range u.modes {
		dirs = append(dirs, d)
	}
	slices.Sort(dirs)
	slices.Reverse(dirs) // contents before the directory that may lock them
	for _, d := range dirs {
		if err := u.root.Chmod(d, u.modes[d]&(fs.ModePerm|fs.ModeSticky|fs.ModeSetgid)); err != nil {
			return err
		}
	}

	return nil
}

// isFile reports whether fi, which is no link, holds data to copy. Windows
// marks files that a cloud drive keeps elsewhere as irregular.
func isFile(fi fs.FileInfo) bool { return fi.Mode().Type()&^fs.ModeIrregular == 0 }

// unreadable reports whether a file could not be copied because of what it
// is, not because the copy is broken: no permission, gone since it was listed,
// or one of the reasons Windows adds.
func unreadable(err error) bool {
	return errors.Is(err, fs.ErrPermission) || errors.Is(err, fs.ErrNotExist) || platform.Unavailable(err)
}

// found is one entry of the copy that a command changed.
type found struct {
	rel string
	fi  fs.FileInfo
	was fs.FileMode // the entry's mode before the command, 0 when it had none
	had bool
}

// harvest stages in sb's B what changed in the copy since the last sync. An
// entry that could not be staged stays unknown to the copy's index, so the
// next harvest tries it again.
func (m *mirror) harvest(sb *Sandbox) error {
	root, err := openWritable(m.tree)
	if err != nil {
		return err
	}
	defer root.Close()

	var changed []found
	seen := map[string]bool{}  // folded path -> is a directory
	exact := map[string]bool{} // paths as they are spelled
	err = listIn(root, ".", func(rel string, fi fs.FileInfo) error {
		seen[foldPath(rel)], exact[rel] = fi.IsDir(), true
		old, had := m.known[rel]
		if !had || old.at != stampOf(fi) {
			changed = append(changed, found{rel, fi, old.at.mode, had})
		}
		return nil
	})
	if err != nil {
		return err
	}

	var gone []string
	for rel := range m.known {
		if !exact[rel] {
			gone = append(gone, rel)
		}
	}
	slices.Sort(gone) // parents first: a deletion takes everything below it
	last := ""
	for _, rel := range gone {
		if last != "" && strings.HasPrefix(rel, last+string(filepath.Separator)) {
			delete(m.known, rel)
			continue
		}
		_, renamed := seen[foldPath(rel)] // only its case changed
		parent := filepath.Dir(rel)
		if !renamed && (parent == "." || seen[foldPath(parent)]) {
			if err := sb.stageDeletion(rel); err != nil {
				return fmt.Errorf("deletion of %s: %w", rel, err)
			}
			last = rel
		}
		delete(m.known, rel)
	}

	var failed []error
	for _, f := range changed {
		if err := m.stage(sb, root, f); err != nil {
			failed = append(failed, fmt.Errorf("%s: %w", f.rel, err))
		}
	}

	return errors.Join(failed...)
}

// stage brings one changed entry of the copy into B.
func (m *mirror) stage(sb *Sandbox, root *os.Root, f found) error {
	dst := filepath.Join(sb.Upper, f.rel)
	delete(m.known, f.rel)

	switch {
	case isLinkIn(root, f):
		target, err := root.Readlink(f.rel)
		if err != nil {
			return err
		}
		if err := sb.stageLink(f.rel, m.paths.toHost(target)); err != nil {
			return err
		}

	case f.fi.IsDir():
		if err := sb.stageDir(f.rel, mode(f.fi), f.had && f.was.IsDir()); err != nil {
			return err
		}

	case isFile(f.fi):
		src, err := openIn(root, f)
		if err != nil {
			return err
		}
		defer src.Close()
		data, err := m.paths.contents(src, f.fi.Size())
		if err != nil {
			return err
		}
		if err := sb.stageFile(f.rel, data, f.fi); err != nil {
			return err
		}

	default:
		// A socket or fifo ended with the processes that used it.
		return root.Remove(f.rel)
	}

	bi, err := os.Lstat(dst)
	if err != nil {
		return err
	}
	m.known[f.rel] = synced{src: dst, from: stampOf(bi), at: stampOf(f.fi)}

	return nil
}

// symlinkIn makes rel a link to target in root.
func symlinkIn(root *os.Root, target, rel string) error {
	if platform.BackslashPaths { // it may have to be a junction, which os.Root cannot make
		return platform.Symlink(target, filepath.Join(root.Name(), rel))
	}

	return root.Symlink(target, rel)
}

// isLinkIn is platform.IsLink for an entry of the copy.
func isLinkIn(root *os.Root, f found) bool {
	if f.fi.Mode()&fs.ModeIrregular == 0 {
		return f.fi.Mode()&fs.ModeSymlink != 0
	}
	_, err := root.Readlink(f.rel)

	return err == nil
}

// openIn opens the file f of the copy, and makes sure it is the one that was
// listed.
func openIn(root *os.Root, f found) (*os.File, error) {
	src, err := root.OpenFile(f.rel, platform.OpenNoWait, 0)
	if errors.Is(err, fs.ErrPermission) {
		if err := root.Chmod(f.rel, f.fi.Mode().Perm()|0o400); err != nil {
			return nil, err
		}
		defer func() { _ = root.Chmod(f.rel, f.fi.Mode().Perm()) }()
		src, err = root.OpenFile(f.rel, platform.OpenNoWait, 0)
	}
	if err != nil {
		return nil, err
	}

	if fi, err := src.Stat(); err != nil || !os.SameFile(fi, f.fi) {
		_ = src.Close()
		return nil, errors.New("replaced while it was being staged")
	}

	return src, nil
}

// foldPath is rel with every name folded, see platform.FoldName.
func foldPath(rel string) string {
	parts := strings.Split(rel, string(filepath.Separator))
	for i := range parts {
		parts[i] = platform.FoldName(parts[i])
	}

	return strings.Join(parts, "/")
}
