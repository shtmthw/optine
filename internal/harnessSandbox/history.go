package harnessSandbox

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/shtmthw/optine/internal/harnessPermissions"
	"github.com/shtmthw/optine/internal/harnessSnapshotter"
	"github.com/shtmthw/optine/internal/platform"
)

// Secure Mode never snapshots the workspace per run, since the agent never
// writes it. /rewind and /revert work on two other records instead:
//
//   - B is snapshotted at the start of every run, as "staged-N" for the
//     user's message N. Manifests keep whiteouts and opaque directories as
//     entries, which git and the plain snapshotter cannot store, and file
//     contents share the content-addressed objects store.
//   - Every merge snapshots the workspace paths it writes, before and after
//     ("merge-K-before", "merge-K-after"), and is logged with the number of
//     messages sent before it.

// Conflict decides whether to overwrite a workspace file the user changed
// after a merge. diff shows the file now ("-") against the version the undo
// would put back ("+"), or notes describe it when it cannot be diffed.
// Returning false keeps the user's file.
type Conflict func(path string, notes, diff []string) bool

// SnapshotStaged records B as it is at the start of the run for message n.
func (sb *Sandbox) SnapshotStaged(n int) error {
	sb.mu.Lock()
	defer sb.mu.Unlock()

	m := map[string]entry{}
	err := filepath.WalkDir(sb.Upper, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == sb.Upper {
			return nil
		}
		rel, err := filepath.Rel(sb.Upper, p)
		if err != nil {
			return err
		}
		fi, err := os.Lstat(p)
		if err != nil {
			return err
		}
		e, err := describe(p, fi, sb.store())
		if err != nil {
			return err
		}
		m[slash(rel)] = e
		return nil
	})
	if err != nil {
		return fmt.Errorf("snapshotting the staged changes: %w", err)
	}

	return sb.saveManifest(stagedID(n), m)
}

func stagedID(n int) string { return "staged-" + strconv.Itoa(n) }

// restoreStaged makes B exactly manifest m (nil: empty).
func (sb *Sandbox) restoreStaged(m map[string]entry) error {
	next := sb.Upper + ".next"
	if err := removeTree(next); err != nil {
		return err
	}
	if err := os.Mkdir(next, 0o700); err != nil {
		return err
	}

	paths := make([]string, 0, len(m))
	for p := range m {
		paths = append(paths, p)
	}
	sort.Strings(paths) // parents before children

	for _, p := range paths {
		e := m[p]
		dst := filepath.Join(next, filepath.FromSlash(p))
		if !harnessPermissions.InsideRoot(next, dst) {
			return fmt.Errorf("snapshot path escapes the staging dir: %s", p)
		}

		switch e.Kind {
		case "dir":
			if err := os.Mkdir(dst, 0o700); err != nil {
				return err
			}
			if e.Opaque {
				if err := setOpaque(dst); err != nil {
					return err
				}
			}
		case "whiteout":
			if err := makeWhiteout(dst); err != nil {
				return err
			}
		case "symlink":
			if err := platform.Symlink(e.Target, dst); err != nil {
				return err
			}
		case "file":
			data, err := harnessSnapshotter.GetObject(sb.store(), e.Hash)
			if err != nil {
				return err
			}
			if err := os.WriteFile(dst, data, 0o600); err != nil {
				return err
			}
			if err := os.Chmod(dst, e.Mode); err != nil {
				return err
			}
		}
		// "other" (fifos, sockets) are not restored.
	}

	// Directory modes last, so a read-only directory does not block its
	// own contents.
	for i := len(paths) - 1; i >= 0; i-- {
		if e := m[paths[i]]; e.Kind == "dir" {
			if err := os.Chmod(filepath.Join(next, filepath.FromSlash(paths[i])), e.Mode); err != nil {
				return err
			}
		}
	}

	return sb.swapUpper(next)
}

// undo puts the workspace paths of merge rec back as they were before it.
// A path whose current entry is not what the merge wrote was changed by the
// user since: conflict decides, and it is kept unless conflict says
// otherwise. It returns the restored and the kept paths.
func (sb *Sandbox) undo(rec mergeRecord, conflict Conflict) (restored, kept []string, err error) {
	before, err := sb.loadManifest(fmt.Sprintf("merge-%d-before", rec.Number))
	if err != nil {
		return nil, nil, err
	}
	after, err := sb.loadManifest(fmt.Sprintf("merge-%d-after", rec.Number))
	if err != nil {
		return nil, nil, err
	}

	return sb.putBack(rec.Paths, after, before, conflict)
}

// putBack sets each workspace path from its expect entry to its want entry,
// asking conflict about paths that are no longer at expect.
func (sb *Sandbox) putBack(paths []string, expect, want map[string]entry, conflict Conflict) (restored, kept []string, err error) {
	var todo []string
	for _, p := range paths {
		cur, err := sb.describeA(p, "")
		if err != nil {
			return restored, kept, err
		}
		if cur.key() == want[p].key() {
			continue // already as wanted
		}
		if cur.key() != expect[p].key() {
			notes, diff := sb.conflictDiff(p, want[p])
			if conflict == nil || !conflict(p, notes, diff) {
				kept = append(kept, p)
				continue
			}
		}
		todo = append(todo, p)
	}

	// Entries of a different kind are removed deepest first, then
	// directories are created top down, then files and links written.
	// A directory the user has since put files in is kept, like a file the
	// user changed.
	sort.Slice(todo, func(i, j int) bool { return strings.Count(todo[i], "/") > strings.Count(todo[j], "/") })
	var ready []string
	for _, p := range todo {
		cur, _ := sb.describeA(p, "")
		if cur.Kind != "absent" && cur.Kind != want[p].Kind {
			err := sb.removeA(filepath.FromSlash(p))
			if errors.Is(err, errNotEmpty) {
				kept = append(kept, p)
				continue
			}
			if err != nil {
				return restored, kept, fmt.Errorf("%s: %w", p, err)
			}
		}
		ready = append(ready, p)
	}
	todo = ready
	sort.Strings(todo)
	for _, p := range todo {
		if want[p].Kind == "absent" {
			continue
		}
		if err := sb.writeA(filepath.FromSlash(p), want[p], ""); err != nil {
			return restored, kept, fmt.Errorf("%s: %w", p, err)
		}
		restored = append(restored, p)
	}
	for _, p := range todo {
		if want[p].Kind == "absent" {
			restored = append(restored, p)
		}
	}
	sort.Strings(restored)

	return restored, kept, nil
}

// conflictDiff shows the workspace file now against the version want.
func (sb *Sandbox) conflictDiff(p string, want entry) (notes, diff []string) {
	cur, _ := sb.readA(p)
	var next []byte
	switch want.Kind {
	case "file":
		next, _ = harnessSnapshotter.GetObject(sb.store(), want.Hash)
	case "absent":
		notes = append(notes, "the undo deletes this file")
	case "symlink":
		notes = append(notes, "the undo puts back a symlink -> "+want.Target)
	}

	more, diff := diffText(cur, next)
	return append(notes, more...), diff
}

// Revert undoes the most recent merge and puts its changes back into
// staging for another review. A path the agent has staged again since keeps
// its newer staged version. It returns the merge's number, the restored
// paths and the paths kept because the user changed them after the merge.
func (sb *Sandbox) Revert(conflict Conflict) (number int, restored, kept []string, err error) {
	sb.mu.Lock()
	defer sb.mu.Unlock()

	log, err := sb.loadMerges()
	if err != nil {
		return 0, nil, nil, err
	}
	if len(log) == 0 {
		return 0, nil, nil, errors.New("no merge to revert in this session")
	}
	rec := &log[len(log)-1]
	if rec.Undone {
		return rec.Number, nil, nil, fmt.Errorf("merge #%d is already reverted; /redo applies it again", rec.Number)
	}

	restored, kept, err = sb.undo(*rec, conflict)
	sb.logRestore("revert", rec.Number, restored, kept)
	if err != nil {
		return rec.Number, restored, kept, err
	}

	after, err := sb.loadManifest(fmt.Sprintf("merge-%d-after", rec.Number))
	if err != nil {
		return rec.Number, restored, kept, err
	}
	for _, p := range restored {
		if err := sb.restageEntry(p, after[p]); err != nil {
			return rec.Number, restored, kept, fmt.Errorf("putting %s back into staging: %w", p, err)
		}
	}

	rec.Undone = true

	return rec.Number, restored, kept, sb.saveMerges(log)
}

// Redo applies the most recently reverted merge again, if no merge came
// after it, and drops what it applied from staging.
func (sb *Sandbox) Redo(conflict Conflict) (number int, restored, kept []string, err error) {
	sb.mu.Lock()
	defer sb.mu.Unlock()

	log, err := sb.loadMerges()
	if err != nil {
		return 0, nil, nil, err
	}
	if len(log) == 0 || !log[len(log)-1].Undone {
		return 0, nil, nil, errors.New("no reverted merge to redo")
	}
	rec := &log[len(log)-1]

	before, err := sb.loadManifest(fmt.Sprintf("merge-%d-before", rec.Number))
	if err != nil {
		return rec.Number, nil, nil, err
	}
	after, err := sb.loadManifest(fmt.Sprintf("merge-%d-after", rec.Number))
	if err != nil {
		return rec.Number, nil, nil, err
	}

	restored, kept, err = sb.putBack(rec.Paths, before, after, conflict)
	sb.logRestore("redo", rec.Number, restored, kept)
	if err != nil {
		return rec.Number, restored, kept, err
	}
	rec.Undone = false
	if err := sb.saveMerges(log); err != nil {
		return rec.Number, restored, kept, err
	}

	return rec.Number, restored, kept, sb.restage(nil)
}

// Rewind takes staging back to its state at the start of the run for
// message m, and undoes every merge made from then on, newest first. Before
// Secure Mode was turned on (m < secureFrom) staging was empty. It returns
// the workspace paths restored and those kept because the user changed them.
func (sb *Sandbox) Rewind(m, secureFrom int, conflict Conflict) (restored, kept []string, err error) {
	sb.mu.Lock()
	defer sb.mu.Unlock()

	var staged map[string]entry
	if m >= secureFrom {
		if staged, err = sb.loadManifest(stagedID(m)); err != nil {
			return nil, nil, fmt.Errorf("no snapshot of the staged changes at message #%d: %w", m, err)
		}
	}

	log, err := sb.loadMerges()
	if err != nil {
		return nil, nil, err
	}

	keep := log
	for i := len(log) - 1; i >= 0 && log[i].AfterMessage >= m; i-- {
		if !log[i].Undone {
			r, k, err := sb.undo(log[i], conflict)
			sb.logRestore("rewind", log[i].Number, r, k)
			restored, kept = append(restored, r...), append(kept, k...)
			if err != nil {
				return restored, kept, err
			}
		}
		keep = log[:i]
	}
	if err := sb.saveMerges(keep); err != nil {
		return restored, kept, err
	}

	if err := sb.restoreStaged(staged); err != nil {
		return restored, kept, fmt.Errorf("restoring the staged changes of message #%d: %w", m, err)
	}
	sb.logPaths("rewind", fmt.Sprintf("staging restored to the start of message #%d", m))

	// Message m's own snapshot stays, so a rewind that fails later on can be
	// tried again; the next run for message m overwrites it.
	return restored, kept, sb.forgetStaged(m + 1)
}

// forgetStaged drops the staged snapshots of message from and later; the
// runs after a rewind reuse those numbers.
func (sb *Sandbox) forgetStaged(from int) error {
	dir := filepath.Join(sb.store(), "manifests")
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, e := range entries {
		num, ok := strings.CutPrefix(e.Name(), "staged-")
		n, err := strconv.Atoi(strings.TrimSuffix(num, ".json"))
		if !ok || err != nil || n < from {
			continue
		}
		if err := os.Remove(filepath.Join(dir, e.Name())); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}

	return nil
}

// restageEntry puts e at p into B, unless B already has an entry there.
func (sb *Sandbox) restageEntry(p string, e entry) error {
	rel := filepath.FromSlash(p)
	if _, err := os.Lstat(filepath.Join(sb.Upper, rel)); err == nil {
		return nil // staged again since the merge; the newer version wins
	}
	if err := sb.stageParents(rel); err != nil {
		return err
	}
	dst := filepath.Join(sb.Upper, rel)

	switch e.Kind {
	case "absent":
		if _, err := sb.lstatA(rel); err != nil {
			return nil // the workspace has nothing to hide
		}
		return makeWhiteout(dst)
	case "dir":
		if err := os.Mkdir(dst, 0o700); err != nil {
			return err
		}
		return os.Chmod(dst, e.Mode)
	case "symlink":
		return platform.Symlink(e.Target, dst)
	case "file":
		data, err := harnessSnapshotter.GetObject(sb.store(), e.Hash)
		if err != nil {
			return err
		}
		if err := os.WriteFile(dst, data, 0o600); err != nil {
			return err
		}
		return os.Chmod(dst, e.Mode)
	}

	return nil
}

func (sb *Sandbox) logRestore(op string, number int, restored, kept []string) {
	for _, p := range restored {
		sb.logPaths(op+" restore "+p, fmt.Sprintf("merge #%d undone or reapplied for this path", number))
	}
	for _, p := range kept {
		sb.logPaths(op+" keep "+p, fmt.Sprintf("merge #%d: the user's newer file was kept", number))
	}
}

func (sb *Sandbox) logPaths(command, reason string) {
	auditPath, err := harnessPermissions.DefaultAuditPath()
	if err != nil {
		return
	}
	_ = harnessPermissions.WriteAudit(auditPath, harnessPermissions.AuditRecord{
		Command: "secure " + command, Dir: sb.Root, Decision: "restore", By: "user", Reason: reason,
	})
}
