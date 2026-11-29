package harnessSandbox

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"syscall"

	"github.com/mattthew/optine/internal/harnessPermissions"
	"github.com/mattthew/optine/internal/harnessSnapshotter"
)

// MergeResult says what Merge did with each item.
type MergeResult struct {
	Number int               // the merge's number for /revert and /rewind; 0 when nothing was written
	Merged []Item            // written into the workspace and dropped from staging
	Stale  []Item            // not written: the workspace or the staged copy changed since the review
	Failed map[string]string // item title -> why it could not be (fully) written; it stays staged
}

// Merge writes the accepted items into the workspace and drops them from
// staging. Everything else stays staged. An accepted item whose files
// changed since the review (Change.Old, Change.New) is not written and comes
// back in Stale, to be decided again. The workspace paths a merge writes are
// snapshotted before and after, so the merge can be undone; afterMessage is
// how many messages the user had sent, which /rewind uses to find the merges
// made after a message.
func (sb *Sandbox) Merge(accepted []Item, afterMessage int) (MergeResult, error) {
	sb.mu.Lock()
	defer sb.mu.Unlock()

	var res MergeResult
	auditPath, err := harnessPermissions.DefaultAuditPath()
	if err != nil {
		return res, fmt.Errorf("not merged: the audit log is unavailable: %w", err)
	}

	var ok []Item
	for _, it := range accepted {
		if sb.stale(it) {
			res.Stale = append(res.Stale, it)
			sb.audit(auditPath, it, "stale", "changed since the review; asked again")
			continue
		}
		ok = append(ok, it)
	}

	if len(ok) == 0 {
		return res, nil
	}

	number, failed, err := sb.apply(ok, afterMessage, auditPath)
	if err != nil {
		return res, err
	}
	res.Number = number
	for _, it := range ok {
		if reason, bad := failed[it.Title]; bad {
			if res.Failed == nil {
				res.Failed = map[string]string{}
			}
			res.Failed[it.Title] = reason
		} else {
			res.Merged = append(res.Merged, it)
		}
	}

	return res, sb.restage(nil)
}

// Reject throws the items' staged changes away: they are dropped from
// staging, so the sandbox sees the workspace's version again. The
// workspace itself is not touched.
func (sb *Sandbox) Reject(items []Item) error {
	sb.mu.Lock()
	defer sb.mu.Unlock()

	auditPath, err := harnessPermissions.DefaultAuditPath()
	if err != nil {
		return fmt.Errorf("not rejected: the audit log is unavailable: %w", err)
	}

	drop := map[string]bool{}
	for _, it := range items {
		if err := sb.audit(auditPath, it, "reject", "dropped from staging; the workspace is unchanged"); err != nil {
			return fmt.Errorf("not rejected: the audit log is unavailable: %w", err)
		}
		for _, p := range it.Paths() {
			drop[p] = true
		}
	}

	return sb.restage(drop)
}

// stale reports whether the workspace or the staging dir changed under the
// item since its review.
func (sb *Sandbox) stale(it Item) bool {
	for _, c := range it.Changes {
		a, err := sb.describeA(c.Path, "")
		if err != nil || a.key() != c.Old {
			return true
		}
		b, err := sb.describeStaged(c.Path)
		if err != nil || b.key() != c.New {
			return true
		}
	}

	return false
}

// apply writes the items into the workspace between two snapshots of the
// paths it touches. failed maps an item's title to why it was not (fully)
// written.
func (sb *Sandbox) apply(items []Item, afterMessage int, auditPath string) (int, map[string]string, error) {
	log, err := sb.loadMerges()
	if err != nil {
		return 0, nil, err
	}
	number := 1
	if len(log) > 0 {
		number = log[len(log)-1].Number + 1
	}

	var paths []string
	for _, it := range items {
		paths = append(paths, it.Paths()...)
	}
	slices.Sort(paths)
	paths = slices.Compact(paths)
	if err := sb.snapshotA(fmt.Sprintf("merge-%d-before", number), paths); err != nil {
		return 0, nil, fmt.Errorf("not merged: snapshot before merge: %w", err)
	}

	// Deletions deepest first, then directories, then files and links, then
	// mode changes, so a file replacing a directory (or the other way round)
	// finds its path free.
	type step struct {
		item string
		c    Change
	}
	var dels, dirs, files, modes []step
	failed := map[string]string{}
	for _, it := range items {
		// Logged before writing: a decision that cannot be logged is not applied.
		if err := sb.audit(auditPath, it, "accept", "merged into the workspace"); err != nil {
			failed[it.Title] = "audit log unavailable: " + err.Error()
			continue
		}
		for _, c := range it.Changes {
			s := step{it.Title, c}
			switch {
			case c.Kind == Deleted:
				dels = append(dels, s)
			case c.Dir:
				dirs = append(dirs, s)
			case c.Kind == ModeOnly:
				modes = append(modes, s)
			default:
				files = append(files, s)
			}
		}
	}
	sort.SliceStable(dels, func(i, j int) bool { return strings.Count(dels[i].c.Path, "/") > strings.Count(dels[j].c.Path, "/") })
	sort.SliceStable(dirs, func(i, j int) bool { return dirs[i].c.Path < dirs[j].c.Path })
	sort.SliceStable(files, func(i, j int) bool { return files[i].c.Path < files[j].c.Path })

	for _, phase := range [][]step{dels, dirs, files, modes} {
		for _, s := range phase {
			if _, bad := failed[s.item]; bad {
				continue
			}
			if err := sb.applyChange(s.c); err != nil {
				failed[s.item] = s.c.Path + ": " + err.Error()
			}
		}
	}

	if err := sb.snapshotA(fmt.Sprintf("merge-%d-after", number), paths); err != nil {
		return 0, nil, fmt.Errorf("merged, but the snapshot after it failed, so it cannot be undone: %w", err)
	}
	log = append(log, mergeRecord{Number: number, AfterMessage: afterMessage, Paths: paths})

	return number, failed, sb.saveMerges(log)
}

// applyChange makes the workspace's entry at c.Path what the staged view has.
func (sb *Sandbox) applyChange(c Change) error {
	if c.Special {
		return errors.New("special files cannot be merged")
	}
	rel := filepath.FromSlash(c.Path)

	switch {
	case c.Kind == Deleted:
		return sb.removeA(rel)

	case c.Dir:
		e, err := sb.describeStaged(c.Path)
		if err != nil {
			return err
		}
		return sb.writeA(rel, e, "")

	case c.Kind == ModeOnly:
		if err := sb.parentsA(rel); err != nil {
			return err
		}
		return os.Chmod(filepath.Join(sb.Root, rel), c.NewMode)
	}

	host, err := sb.FS().(view).hostPath(filepath.Join(sb.Root, rel))
	if err != nil {
		return err
	}
	fi, err := os.Lstat(host)
	if err != nil {
		return err
	}
	e, err := describe(host, fi, "")
	if err != nil {
		return err
	}

	return sb.writeA(rel, e, host)
}

// writeA makes the workspace's entry at rel equal e. A file's bytes come
// from src, or from the snapshot store when src is "". Parents are created
// as plain directories; a parent that is a symlink is refused, so nothing is
// ever written through a link.
func (sb *Sandbox) writeA(rel string, e entry, src string) error {
	if err := sb.parentsA(rel); err != nil {
		return err
	}
	dst := filepath.Join(sb.Root, rel)
	cur, curErr := os.Lstat(dst)

	switch e.Kind {
	case "absent":
		return sb.removeA(rel)

	case "dir":
		if curErr == nil && !cur.IsDir() {
			if err := os.Remove(dst); err != nil {
				return err
			}
			curErr = fs.ErrNotExist
		}
		if curErr != nil {
			if err := os.Mkdir(dst, 0o700); err != nil {
				return err
			}
		}
		return os.Chmod(dst, e.Mode)

	case "symlink":
		if curErr == nil && cur.IsDir() {
			if err := sb.removeA(rel); err != nil { // replacing a directory
				return err
			}
		}
		tmp := filepath.Join(filepath.Dir(dst), ".optine-link-"+filepath.Base(dst))
		_ = os.Remove(tmp)
		if err := os.Symlink(e.Target, tmp); err != nil {
			return err
		}
		return os.Rename(tmp, dst)

	case "file":
		if curErr == nil && cur.IsDir() {
			if err := sb.removeA(rel); err != nil { // replacing a directory
				return err
			}
		}
		var data []byte
		var err error
		if src != "" {
			data, err = os.ReadFile(src)
		} else {
			data, err = harnessSnapshotter.GetObject(sb.store(), e.Hash)
		}
		if err != nil {
			return err
		}
		if curErr == nil && cur.Mode()&fs.ModeSymlink != 0 {
			if err := os.Remove(dst); err != nil { // replace the link itself, never its target
				return err
			}
		}
		if err := harnessSnapshotter.WriteAtomic(dst, data, e.Mode.Perm()); err != nil {
			return err
		}
		return os.Chmod(dst, e.Mode)
	}

	return fmt.Errorf("cannot write a %s entry", e.Kind)
}

// errNotEmpty means a directory to remove holds files nobody reviewed.
var errNotEmpty = errors.New("directory is not empty: it holds files that were not part of this change")

// removeA removes the workspace's entry at rel; a directory only when empty,
// so nothing that was not shown is deleted.
func (sb *Sandbox) removeA(rel string) error {
	if err := sb.parentsA(rel); err != nil {
		return err
	}
	err := os.Remove(filepath.Join(sb.Root, rel))
	switch {
	case err == nil, errors.Is(err, fs.ErrNotExist):
		return nil
	case errors.Is(err, syscall.ENOTEMPTY), errors.Is(err, syscall.EEXIST):
		return errNotEmpty
	}

	return err
}

// parentsA makes every parent of rel a real directory in the workspace,
// creating missing ones 0755 and refusing links and files on the way.
func (sb *Sandbox) parentsA(rel string) error {
	parts := strings.Split(rel, string(filepath.Separator))
	cur := sb.Root
	for _, part := range parts[:len(parts)-1] {
		cur = filepath.Join(cur, part)
		fi, err := os.Lstat(cur)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			if err := os.Mkdir(cur, 0o755); err != nil {
				return err
			}
		case err != nil:
			return err
		case fi.Mode()&fs.ModeSymlink != 0:
			return fmt.Errorf("%s is a symlink; a merge never writes through links", cur)
		case !fi.IsDir():
			return fmt.Errorf("%s is not a directory", cur)
		}
	}

	return nil
}

// restage rebuilds B from a fresh comparison with the workspace, keeping
// every change except those at the paths in drop. Changes that now match the
// workspace (just merged, or rewritten unchanged) fall out by themselves. The
// new B uses explicit whiteouts instead of opaque directories.
func (sb *Sandbox) restage(drop map[string]bool) error {
	changes, _, err := sb.scan()
	if err != nil {
		return err
	}

	var keep []Change
	for _, c := range changes {
		if !drop[c.Path] {
			keep = append(keep, c)
		}
	}

	return sb.rebuild(keep)
}

// rebuild writes a new B holding exactly keep, then swaps it in.
func (sb *Sandbox) rebuild(keep []Change) error {
	next := sb.Upper + ".next"
	if err := removeTree(next); err != nil {
		return err
	}
	if err := os.Mkdir(next, 0o700); err != nil {
		return err
	}

	sort.SliceStable(keep, func(i, j int) bool { return keep[i].Path < keep[j].Path })

	// As in overlayfs, a whiteout of a directory and a staged file or link
	// both hide everything below their path.
	var covers []string
	for _, c := range keep {
		if (c.Kind == Deleted && c.Dir) || (c.Kind != Deleted && !c.Dir) {
			covers = append(covers, c.Path)
		}
	}

	for _, c := range keep {
		if c.Kind != Deleted || coveredBy(covers, c.Path) {
			continue
		}
		if err := sb.makeParents(next, c.Path); err != nil {
			return err
		}
		if err := makeWhiteout(filepath.Join(next, filepath.FromSlash(c.Path))); err != nil {
			return err
		}
	}

	for _, c := range keep {
		if c.Kind == Deleted || coveredBy(covers, c.Path) {
			continue
		}
		if err := sb.makeParents(next, c.Path); err != nil {
			return err
		}
		dst := filepath.Join(next, filepath.FromSlash(c.Path))
		if fi, err := os.Lstat(dst); err == nil && isWhiteout(fi) {
			if err := os.Remove(dst); err != nil { // a file replacing a deleted directory
				return err
			}
		}

		if c.Dir {
			if err := os.Mkdir(dst, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
				return err
			}
			if err := os.Chmod(dst, c.NewMode); err != nil {
				return err
			}
			continue
		}
		if err := os.Rename(filepath.Join(sb.Upper, filepath.FromSlash(c.Path)), dst); err != nil {
			return err
		}
	}

	return sb.swapUpper(next)
}

// makeParents creates the parents of rel in base (a new B) with the modes of
// B's current directories. A parent that is a whiteout becomes an opaque
// directory, so the workspace's deleted directory stays hidden below it.
func (sb *Sandbox) makeParents(base, rel string) error {
	parts := strings.Split(rel, "/")
	for i := 1; i < len(parts); i++ {
		sub := filepath.Join(parts[:i]...)
		dst := filepath.Join(base, sub)

		fi, err := os.Lstat(dst)
		opaque := false
		switch {
		case err == nil && fi.IsDir():
			continue
		case err == nil && isWhiteout(fi):
			if err := os.Remove(dst); err != nil {
				return err
			}
			opaque = true
		case err == nil:
			return fmt.Errorf("%s is not a directory", sub)
		}

		perm := fs.FileMode(0o755)
		if bi, err := os.Lstat(filepath.Join(sb.Upper, sub)); err == nil && bi.IsDir() {
			perm = mode(bi)
		} else if ai, err := sb.lstatA(sub); err == nil && ai.IsDir() {
			perm = mode(ai)
		}
		if err := os.Mkdir(dst, 0o700); err != nil {
			return err
		}
		if opaque {
			if err := setOpaque(dst); err != nil {
				return err
			}
		}
		if err := os.Chmod(dst, perm); err != nil {
			return err
		}
	}

	return nil
}

// swapUpper replaces B with next.
func (sb *Sandbox) swapUpper(next string) error {
	old := sb.Upper + ".old"
	if err := removeTree(old); err != nil {
		return err
	}
	if err := os.Rename(sb.Upper, old); err != nil {
		return err
	}
	if err := os.Rename(next, sb.Upper); err != nil {
		_ = os.Rename(old, sb.Upper)
		return err
	}

	return removeTree(old)
}

func coveredBy(dirs []string, p string) bool {
	for _, d := range dirs {
		if strings.HasPrefix(p, d+"/") {
			return true
		}
	}

	return false
}

// Discard throws every staged change away and returns the paths it dropped.
func (sb *Sandbox) Discard() ([]string, error) {
	sb.mu.Lock()
	defer sb.mu.Unlock()

	auditPath, err := harnessPermissions.DefaultAuditPath()
	if err != nil {
		return nil, fmt.Errorf("not discarded: the audit log is unavailable: %w", err)
	}

	changes, _, err := sb.scan()
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, c := range changes {
		paths = append(paths, c.Path)
	}
	if err := sb.auditPaths(auditPath, "discard", paths, "/discard: staged change thrown away"); err != nil {
		return nil, fmt.Errorf("not discarded: the audit log is unavailable: %w", err)
	}

	if err := removeTree(sb.Upper); err != nil {
		return nil, err
	}

	return paths, os.Mkdir(sb.Upper, 0o700)
}

// audit logs one decision per path of it.
func (sb *Sandbox) audit(auditPath string, it Item, decision, reason string) error {
	return sb.auditPaths(auditPath, decision, it.Paths(), reason)
}

func (sb *Sandbox) auditPaths(auditPath, decision string, paths []string, reason string) error {
	for _, p := range paths {
		if err := harnessPermissions.WriteAudit(auditPath, harnessPermissions.AuditRecord{
			Command:  "secure " + decision + " " + p,
			Dir:      sb.Root,
			Decision: decision,
			By:       "user",
			Reason:   reason,
		}); err != nil {
			return err
		}
	}

	return nil
}

// mergeRecord is one merge in <sandbox>/merges.json.
type mergeRecord struct {
	Number       int      `json:"number"`
	AfterMessage int      `json:"afterMessage"` // user messages sent before the merge
	Paths        []string `json:"paths"`
	Undone       bool     `json:"undone,omitempty"`
}

func (sb *Sandbox) store() string { return filepath.Join(sb.Dir, "snapshots") }

func (sb *Sandbox) loadMerges() ([]mergeRecord, error) {
	data, err := os.ReadFile(filepath.Join(sb.Dir, "merges.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var log []mergeRecord
	return log, json.Unmarshal(data, &log)
}

func (sb *Sandbox) saveMerges(log []mergeRecord) error {
	data, err := json.MarshalIndent(log, "", "  ")
	if err != nil {
		return err
	}

	return harnessSnapshotter.WriteAtomic(filepath.Join(sb.Dir, "merges.json"), data, 0o600)
}

// snapshotA stores the workspace's current entries at paths as manifest id.
func (sb *Sandbox) snapshotA(id string, paths []string) error {
	m := map[string]entry{}
	for _, p := range paths {
		e, err := sb.describeA(p, sb.store())
		if err != nil {
			return err
		}
		m[p] = e
	}

	return sb.saveManifest(id, m)
}

func (sb *Sandbox) saveManifest(id string, m map[string]entry) error {
	data, err := json.Marshal(m)
	if err != nil {
		return err
	}

	return harnessSnapshotter.WriteAtomic(filepath.Join(sb.store(), "manifests", id+".json"), data, 0o600)
}

func (sb *Sandbox) loadManifest(id string) (map[string]entry, error) {
	data, err := os.ReadFile(filepath.Join(sb.store(), "manifests", id+".json"))
	if err != nil {
		return nil, err
	}
	m := map[string]entry{}

	return m, json.Unmarshal(data, &m)
}
