package harnessSandbox

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/shtmthw/optine/internal/harnessPermissions"
	"github.com/shtmthw/optine/internal/harnessSnapshotter"
	"github.com/shtmthw/optine/internal/platform"
)

// Change kinds.
const (
	Added    = "added"
	Modified = "modified"
	Deleted  = "deleted"
	ModeOnly = "mode changed"
)

// Change is one difference between the staged view and the workspace as it
// is now. Merging it makes the workspace's entry at Path equal the staged one.
type Change struct {
	Path    string      // workspace-relative, slash separated
	Kind    string      // Added, Modified, Deleted or ModeOnly
	Dir     bool        // a directory: an added empty one, a deleted one, or a mode change
	Link    string      // the staged entry is a symlink to Link
	Escapes bool        // Link points outside the workspace
	Special bool        // the staged entry is a fifo, socket or device; it can only be rejected
	OldMode fs.FileMode // the workspace's mode, 0 when it has nothing here
	NewMode fs.FileMode // the staged mode, 0 when deleted
	Risk    string      // why this change deserves a careful look, "" if nothing stands out
	Bulk    string      // the generated or dependency dir it is in, e.g. "node_modules/"
	Old     string      // the workspace's entry when the review was built (entry key)
	New     string      // the staged entry when the review was built (entry key)

	group string // the dir whose deletion or replacement this change is part of
	title string // that group's title
}

// Item is one review decision: a single change, or a group decided as one
// (a bulk dir such as node_modules/, or a deleted or replaced directory).
type Item struct {
	Title   string
	Changes []Change
}

// Review lists every staged change against the workspace as it is now, as
// review items: source files first, then deleted or replaced directories,
// then bulk dirs. unchanged counts staged entries that change nothing (a
// file rewritten with the same bytes); the next Merge drops them.
func (sb *Sandbox) Review() (items []Item, unchanged int, err error) {
	sb.mu.Lock()
	defer sb.mu.Unlock()

	changes, unchanged, err := sb.scan()
	if err != nil {
		return nil, 0, err
	}
	sb.annotate(changes)

	return group(changes), unchanged, nil
}

// Count is a cheap count of staged entries for the status line: files,
// links and deletions in B. It is not the number of review items.
func (sb *Sandbox) Count() int {
	sb.mu.Lock()
	defer sb.mu.Unlock()

	n := 0
	_ = filepath.WalkDir(sb.Upper, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			n++
		}
		return nil
	})

	return n
}

// scan walks B and compares every entry with the workspace's.
func (sb *Sandbox) scan() (changes []Change, unchanged int, err error) {
	var replaced []Change // directories of B that replace a file of the workspace

	err = filepath.WalkDir(sb.Upper, func(p string, d fs.DirEntry, werr error) error {
		if werr != nil {
			return werr
		}
		if p == sb.Upper {
			return nil
		}
		rel, err := filepath.Rel(sb.Upper, p)
		if err != nil {
			return err
		}
		bi, err := os.Lstat(p)
		if err != nil {
			return err
		}
		ai, aerr := sb.lstatA(rel)
		inA := aerr == nil

		switch {
		case isWhiteout(p, bi):
			if !inA {
				unchanged++
				return nil
			}
			if ai.IsDir() {
				return sb.deletedTree(&changes, rel, rel+"/ deleted", true)
			}
			changes = append(changes, sb.deletedChange(rel, ai))

		case bi.IsDir():
			switch {
			case inA && ai.IsDir():
				if isOpaque(p) {
					if err := sb.hiddenUnder(&changes, rel); err != nil {
						return err
					}
				}
				if mode(ai) != mode(bi) {
					changes = append(changes, Change{Path: slash(rel), Kind: ModeOnly, Dir: true, OldMode: mode(ai), NewMode: mode(bi), Old: dirKey(ai), New: dirKey(bi)})
				}
			case inA:
				// A directory replaces a file of the workspace: one decision
				// for the file's deletion and everything in the directory. For
				// an empty directory that is this one change.
				c := sb.deletedChange(rel, ai)
				c.Risk, c.New = "a directory replaces this file", dirKey(bi)
				if empty, _ := isEmptyDir(p); empty {
					c.Kind, c.Dir, c.NewMode = Added, true, mode(bi)
				} else {
					c.group, c.title = slash(rel)+"/", rel+"/ replaces a file"
					replaced = append(replaced, c)
				}
				changes = append(changes, c)
			default:
				if empty, _ := isEmptyDir(p); empty {
					changes = append(changes, Change{Path: slash(rel), Kind: Added, Dir: true, NewMode: mode(bi), New: dirKey(bi)})
				}
			}

		default:
			newEntry, err := describe(p, bi, "")
			if err != nil {
				return err
			}
			c := Change{Path: slash(rel), NewMode: mode(bi), New: newEntry.key()}
			if newEntry.Kind == "symlink" {
				c.Link = newEntry.Target
				c.NewMode = 0
			}
			c.Special = newEntry.Kind == "other"

			switch {
			case inA && ai.IsDir():
				// A file replaces a directory of the workspace: one decision.
				// The directory itself goes with this change, which expects it.
				title := rel + " replaces a directory"
				if err := sb.deletedTree(&changes, rel, title, false); err != nil {
					return err
				}
				c.Kind, c.group, c.title = Added, rel+"/", title
				c.Old = dirKey(ai) // what the workspace has here until the group is merged
			case !inA:
				c.Kind = Added
			default:
				oldEntry, err := describe(filepath.Join(sb.Root, rel), ai, "")
				if err != nil {
					return err
				}
				c.Old, c.OldMode = oldEntry.key(), mode(ai)
				if oldEntry.Kind == "symlink" {
					c.OldMode = 0
				}
				switch {
				case c.Old == c.New:
					unchanged++
					return nil
				case oldEntry.Kind == newEntry.Kind && oldEntry.Hash == newEntry.Hash && oldEntry.Target == newEntry.Target:
					c.Kind = ModeOnly
				default:
					c.Kind = Modified
				}
			}
			changes = append(changes, c)
		}

		return nil
	})

	// What a directory that replaces a file holds is decided with it.
	for _, r := range replaced {
		for i := range changes {
			if strings.HasPrefix(changes[i].Path, r.group) {
				changes[i].group, changes[i].title = r.group, r.title
			}
		}
	}

	return changes, unchanged, err
}

// deletedChange is the deletion of the workspace's non-directory entry.
func (sb *Sandbox) deletedChange(rel string, ai fs.FileInfo) Change {
	old, _ := describe(filepath.Join(sb.Root, rel), ai, "")
	c := Change{Path: slash(rel), Kind: Deleted, Old: old.key(), OldMode: mode(ai)}
	if old.Kind == "symlink" {
		c.OldMode = 0
	}

	return c
}

// deletedTree adds the deletion of everything in the workspace's directory
// rel, and of rel itself when withRoot is set, as one group.
func (sb *Sandbox) deletedTree(changes *[]Change, rel, title string, withRoot bool) error {
	group := slash(rel) + "/"
	top := filepath.Join(sb.Root, rel)

	return filepath.WalkDir(top, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == top && !withRoot {
			return nil
		}
		sub, err := filepath.Rel(sb.Root, p)
		if err != nil {
			return err
		}
		fi, err := os.Lstat(p)
		if err != nil {
			return err
		}

		c := sb.deletedChange(sub, fi)
		if fi.IsDir() {
			c = Change{Path: slash(sub), Kind: Deleted, Dir: true, OldMode: mode(fi), Old: dirKey(fi)}
		}
		c.group, c.title = group, title
		*changes = append(*changes, c)

		return nil
	})
}

// hiddenUnder adds the deletion of what the workspace has under rel that the
// opaque staged directory rel hides and does not have itself.
func (sb *Sandbox) hiddenUnder(changes *[]Change, rel string) error {
	group := slash(rel) + "/"
	title := rel + "/ was replaced: entries the agent's version does not have are deleted"
	top := filepath.Join(sb.Root, rel)

	return filepath.WalkDir(top, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == top {
			return nil
		}
		sub, err := filepath.Rel(sb.Root, p)
		if err != nil {
			return err
		}
		staged := filepath.Join(sb.Upper, sub)
		if bi, err := os.Lstat(staged); err == nil {
			// Staged too: the walk of B reports it, and all of the
			// directory below it when B has a file, link, whiteout or
			// opaque directory there.
			if d.IsDir() && (!bi.IsDir() || isOpaque(staged)) {
				return filepath.SkipDir
			}
			return nil
		}

		fi, err := os.Lstat(p)
		if err != nil {
			return err
		}
		if fi.IsDir() {
			before := len(*changes)
			if err := sb.deletedTree(changes, sub, title, true); err != nil {
				return err
			}
			for i := before; i < len(*changes); i++ {
				(*changes)[i].group = group
			}
			return filepath.SkipDir
		}

		c := sb.deletedChange(sub, fi)
		c.group, c.title = group, title
		*changes = append(*changes, c)

		return nil
	})
}

// lstatA returns the workspace's entry at rel without following a link on
// the way: an ancestor that is a symlink or not a directory means the
// workspace has nothing at rel that a merge could write through.
func (sb *Sandbox) lstatA(rel string) (fs.FileInfo, error) {
	parts := strings.Split(rel, string(filepath.Separator))
	cur := sb.Root
	for i, part := range parts {
		cur = filepath.Join(cur, part)
		fi, err := os.Lstat(cur)
		if err != nil {
			return nil, err
		}
		if i == len(parts)-1 {
			return fi, nil
		}
		if !fi.IsDir() {
			return nil, &fs.PathError{Op: "lstat", Path: cur, Err: syscall.ENOTDIR}
		}
	}

	return nil, &fs.PathError{Op: "lstat", Path: rel, Err: syscall.ENOENT}
}

// annotate marks risky changes and bulk dirs.
func (sb *Sandbox) annotate(changes []Change) {
	var dirs []string
	seen := map[string]bool{}
	for _, c := range changes {
		parts := strings.Split(c.Path, "/")
		for i := 1; i <= len(parts); i++ {
			d := strings.Join(parts[:i], "/")
			if (i < len(parts) || c.Dir) && !seen[d] {
				seen[d] = true
				dirs = append(dirs, d)
			}
		}
	}
	ignored := gitIgnoredDirs(sb.Root, dirs)

	for i := range changes {
		c := &changes[i]
		c.Risk = joinReasons(c.Risk, riskOf(sb.Root, c))

		parts := strings.Split(c.Path, "/")
		if parts[0] == ".git" {
			continue // never folded into a bulk dir: hooks and config run code
		}
		for j := 1; j <= len(parts); j++ {
			if j == len(parts) && !c.Dir {
				break
			}
			d := strings.Join(parts[:j], "/")
			if harnessSnapshotter.SkipsDir(parts[j-1]) || ignored[d] {
				c.Bulk = d + "/"
				break
			}
		}
	}
}

// riskOf names what makes a change dangerous to accept unread.
func riskOf(root string, c *Change) string {
	p, base := c.Path, path.Base(c.Path)
	var reasons []string
	add := func(r string) { reasons = append(reasons, r) }

	switch {
	case strings.HasPrefix(p, ".git/hooks/"):
		add("git hook: runs on your git commands")
	case p == ".git/config":
		add("git config: can make git run programs")
	case p == ".git" || strings.HasPrefix(p, ".git/"):
		add("inside .git")
	}
	switch base {
	case "Makefile", "makefile", "GNUmakefile", "justfile", "Justfile", "Taskfile.yml", "Rakefile", "build.gradle", "build.gradle.kts", "pom.xml", "CMakeLists.txt", "setup.py", "build.rs":
		add("build script")
	case "package.json":
		add("package.json: can define install and run scripts")
	case ".envrc":
		add(".envrc: direnv runs it when you cd here")
	case ".bashrc", ".bash_profile", ".bash_login", ".profile", ".zshrc", ".zprofile", ".zshenv", ".zlogin", ".config.fish", "config.fish":
		add("shell startup file")
	case ".npmrc", ".yarnrc", ".yarnrc.yml", ".pypirc", "pip.conf":
		add("package manager config")
	case ".gitattributes", ".gitmodules":
		add("git config file")
	case ".gitlab-ci.yml", ".travis.yml", "azure-pipelines.yml", "Jenkinsfile", "bitbucket-pipelines.yml", ".drone.yml":
		add("CI config: runs in your pipelines")
	}
	if strings.HasPrefix(p, ".github/workflows/") || strings.HasPrefix(p, ".github/actions/") || strings.HasPrefix(p, ".circleci/") || strings.HasPrefix(p, ".buildkite/") {
		add("CI config: runs in your pipelines")
	}
	if strings.HasPrefix(p, ".vscode/") || strings.HasPrefix(p, ".idea/") {
		add("editor config: can define tasks that run")
	}
	if strings.HasSuffix(base, ".mk") {
		add("build script")
	}

	if !c.Dir && c.Link == "" && c.Kind != Deleted {
		if (c.OldMode^c.NewMode)&0o111 != 0 || (c.Kind == Added && c.NewMode&0o111 != 0) {
			add("executable bit changed")
		}
		if c.NewMode&(fs.ModeSetuid|fs.ModeSetgid) != 0 {
			add("setuid or setgid bit")
		}
	}
	if c.Link != "" {
		target := c.Link
		if !filepath.IsAbs(target) {
			target = filepath.Join(root, filepath.Dir(filepath.FromSlash(c.Path)), target)
		}
		if !harnessPermissions.InsideRoot(root, filepath.Clean(target)) {
			c.Escapes = true
			add("symlink points outside the workspace")
		}
	}
	if c.Special {
		add("special file (fifo, socket or device): it cannot be merged, only rejected")
	}

	return strings.Join(reasons, "; ")
}

func joinReasons(a, b string) string {
	switch {
	case a == "":
		return b
	case b == "":
		return a
	}
	return a + "; " + b
}

// gitIgnoredDirs returns which of dirs the workspace's git ignores, or nil
// when it is not a git repository or git is unavailable.
func gitIgnoredDirs(root string, dirs []string) map[string]bool {
	if len(dirs) == 0 {
		return nil
	}
	if _, err := os.Stat(filepath.Join(root, ".git")); err != nil {
		return nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var in strings.Builder
	for _, d := range dirs {
		in.WriteString(d + "/\x00")
	}
	cmd := exec.CommandContext(ctx, "git", "-C", root, "check-ignore", "--no-index", "-z", "--stdin")
	cmd.Env = harnessPermissions.CleanEnv()
	cmd.Stdin = strings.NewReader(in.String())
	out, _ := cmd.Output() // exit status 1 just means nothing is ignored

	ignored := map[string]bool{}
	for _, d := range strings.Split(string(out), "\x00") {
		if d = strings.TrimSuffix(d, "/"); d != "" {
			ignored[d] = true
		}
	}

	return ignored
}

// group turns changes into review items.
func group(changes []Change) []Item {
	var singles, groups, bulks []Item
	index := map[string]int{}

	for _, c := range changes {
		key, title := "", ""
		switch {
		case c.Bulk != "":
			key, title = "bulk:"+c.Bulk, c.Bulk
		case c.group != "":
			key, title = "dir:"+c.group, c.title
		}

		if key == "" {
			singles = append(singles, Item{Title: c.Path, Changes: []Change{c}})
			continue
		}
		if i, ok := index[key]; ok {
			if strings.HasPrefix(key, "bulk:") {
				bulks[i].Changes = append(bulks[i].Changes, c)
			} else {
				groups[i].Changes = append(groups[i].Changes, c)
			}
			continue
		}
		if strings.HasPrefix(key, "bulk:") {
			index[key] = len(bulks)
			bulks = append(bulks, Item{Title: title, Changes: []Change{c}})
		} else {
			index[key] = len(groups)
			groups = append(groups, Item{Title: title, Changes: []Change{c}})
		}
	}

	for i := range bulks {
		bulks[i].Title = fmt.Sprintf("%s: %d entries (generated or dependency files)", bulks[i].Title, len(bulks[i].Changes))
	}
	for i := range groups {
		groups[i].Title = fmt.Sprintf("%s (%d entries)", groups[i].Title, len(groups[i].Changes))
	}

	byTitle := func(items []Item) {
		sort.SliceStable(items, func(i, j int) bool { return items[i].Title < items[j].Title })
	}
	byTitle(singles)
	byTitle(groups)
	byTitle(bulks)

	return append(append(singles, groups...), bulks...)
}

// Risky reports the item's risk reasons, "" when none of its changes has one.
func (it Item) Risky() string {
	var reasons []string
	seen := map[string]bool{}
	for _, c := range it.Changes {
		for _, r := range strings.Split(c.Risk, "; ") {
			if r != "" && !seen[r] {
				seen[r] = true
				reasons = append(reasons, r)
			}
		}
	}

	return strings.Join(reasons, "; ")
}

// Paths lists the item's workspace-relative paths.
func (it Item) Paths() []string {
	out := make([]string, len(it.Changes))
	for i, c := range it.Changes {
		out[i] = c.Path
	}

	return out
}

// entry is one path in a snapshot manifest, and the comparable description
// of a file system entry the review and merge check hashes with.
type entry struct {
	Kind   string      `json:"kind"` // file, symlink, dir, whiteout, absent, other
	Hash   string      `json:"hash,omitempty"`
	Mode   fs.FileMode `json:"mode,omitempty"`
	Target string      `json:"target,omitempty"`
	Opaque bool        `json:"opaque,omitempty"`
}

// key is the entry as one comparable string; "" for absent.
func (e entry) key() string {
	switch e.Kind {
	case "", "absent":
		return ""
	case "symlink":
		return "symlink:" + e.Target
	case "file":
		return fmt.Sprintf("file:%o:%s", e.Mode, e.Hash)
	}

	return fmt.Sprintf("%s:%o", e.Kind, e.Mode)
}

// describe returns the entry at p (fi from Lstat). A file's content is
// hashed, and stored in store/objects when store is set.
func describe(p string, fi fs.FileInfo, store string) (entry, error) {
	switch {
	case isWhiteout(p, fi):
		return entry{Kind: "whiteout"}, nil

	case platform.IsLink(p, fi):
		target, err := os.Readlink(p)
		return entry{Kind: "symlink", Target: target}, err

	case fi.IsDir():
		return entry{Kind: "dir", Mode: mode(fi), Opaque: isOpaque(p)}, nil

	case fi.Mode().IsRegular():
		if store != "" {
			data, err := os.ReadFile(p)
			if err != nil {
				return entry{}, err
			}
			hash, err := harnessSnapshotter.PutObject(store, data)
			return entry{Kind: "file", Mode: mode(fi), Hash: hash}, err
		}
		f, err := os.Open(p)
		if err != nil {
			return entry{}, err
		}
		defer f.Close()
		h := sha256.New()
		if _, err := io.Copy(h, f); err != nil {
			return entry{}, err
		}
		return entry{Kind: "file", Mode: mode(fi), Hash: hex.EncodeToString(h.Sum(nil))}, nil
	}

	return entry{Kind: "other", Mode: fi.Mode()}, nil
}

// describeA is the workspace's entry at rel, absent when lstatA finds none.
func (sb *Sandbox) describeA(rel, store string) (entry, error) {
	fi, err := sb.lstatA(filepath.FromSlash(rel))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
			return entry{Kind: "absent"}, nil
		}
		return entry{}, err
	}

	return describe(filepath.Join(sb.Root, filepath.FromSlash(rel)), fi, store)
}

// describeStaged is the entry the sandbox view shows at rel, absent when it
// shows none.
func (sb *Sandbox) describeStaged(rel string) (entry, error) {
	host, err := sb.FS().(view).hostPath(filepath.Join(sb.Root, filepath.FromSlash(rel)))
	if err != nil {
		return entry{Kind: "absent"}, nil
	}
	fi, err := os.Lstat(host)
	if err != nil {
		return entry{Kind: "absent"}, nil
	}

	return describe(host, fi, "")
}

func dirKey(fi fs.FileInfo) string { return entry{Kind: "dir", Mode: mode(fi)}.key() }

// mode is the permission and special bits a merge preserves.
func mode(fi fs.FileInfo) fs.FileMode {
	return fi.Mode() & (fs.ModePerm | fs.ModeSetuid | fs.ModeSetgid | fs.ModeSticky)
}

func slash(rel string) string { return filepath.ToSlash(rel) }

func isEmptyDir(p string) (bool, error) {
	f, err := os.Open(p)
	if err != nil {
		return false, err
	}
	defer f.Close()
	_, err = f.Readdirnames(1)

	return errors.Is(err, io.EOF), nil
}
