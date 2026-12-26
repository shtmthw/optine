package harnessSandbox

import (
	"fmt"
	"hash/fnv"
	"math/rand"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// TestRandomFlows drives random sequences of everything that touches the
// workspace (A) and the staging dir (B): the agent writing and deleting in
// the sandbox, the user editing and deleting their files, reviews with
// random accept, reject and skip (sometimes with a file changed between the
// review and the merge), /discard, /revert, /redo, new messages and
// /rewind. After every step the real workspace, the sandbox's view, the
// review list and the conflict prompts are checked against a small model.
//
// OPTINE_FLOW_SEEDS and OPTINE_FLOW_STEPS run more of them.
func TestRandomFlows(t *testing.T) {
	seeds, steps := 6, 45
	if runtime.GOOS != "linux" { // starting a sandbox takes longer there
		seeds = 2
	}
	if testing.Short() || raceEnabled {
		seeds, steps = 1, 15
	}
	if v, err := strconv.Atoi(os.Getenv("OPTINE_FLOW_SEEDS")); err == nil {
		seeds = v
	}
	if v, err := strconv.Atoi(os.Getenv("OPTINE_FLOW_STEPS")); err == nil {
		steps = v
	}

	for seed := 1; seed <= seeds; seed++ {
		t.Run("seed"+strconv.Itoa(seed), func(t *testing.T) {
			newFlow(t, int64(seed)).run(steps)
		})
	}
}

var flowPaths = []string{"a.txt", "b.txt", "c.txt", "d/x.txt"}

// model is what the workspace and staging must be. A staged nil is a
// deletion (a whiteout).
type model struct {
	a      map[string]string
	s      map[string]*string
	snaps  map[int]map[string]*string // B at the start of each message
	merges []modelMerge
	n      int // messages sent
}

type modelMerge struct {
	after          int
	paths          []string
	before, afterA map[string]*string // workspace entries, nil = absent
	undone         bool
}

type flow struct {
	t     *testing.T
	sb    *Sandbox
	ws    string
	rng   *rand.Rand
	seed  int64
	step  int
	m     model
	trace []string
	asked []string // conflict prompts the implementation showed this step
	stats map[string]int
}

func newFlow(t *testing.T, seed int64) *flow {
	sb, ws := newSandbox(t, map[string]string{"a.txt": "a0", "b.txt": "b0", "d/x.txt": "x0"})
	f := &flow{
		t: t, sb: sb, ws: ws, seed: seed, rng: rand.New(rand.NewSource(seed)), stats: map[string]int{},
		m: model{a: map[string]string{"a.txt": "a0", "b.txt": "b0", "d/x.txt": "x0"}, s: map[string]*string{}, snaps: map[int]map[string]*string{}},
	}
	f.newMessage()

	return f
}

func (f *flow) run(steps int) {
	ops := []struct {
		weight int
		do     func()
	}{
		{6, f.agentWrite}, {3, f.agentDelete}, {3, f.userEdit}, {1, f.userDelete},
		{4, f.reviewAndMerge}, {1, f.discard}, {2, f.revert}, {2, f.redo},
		{3, f.newMessage}, {2, f.rewind},
	}
	total := 0
	for _, o := range ops {
		total += o.weight
	}

	for f.step = 1; f.step <= steps; f.step++ {
		f.asked = nil
		pick := f.rng.Intn(total)
		for _, o := range ops {
			if pick < o.weight {
				o.do()
				break
			}
			pick -= o.weight
		}
		f.check()
	}

	var keys []string
	for k := range f.stats {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var parts []string
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s=%d", k, f.stats[k]))
	}
	f.t.Logf("seed %d: %s", f.seed, strings.Join(parts, " "))
}

func (f *flow) logf(format string, args ...any) {
	f.trace = append(f.trace, fmt.Sprintf("%2d: ", f.step)+fmt.Sprintf(format, args...))
}

func (f *flow) fail(format string, args ...any) {
	f.t.Helper()
	f.t.Fatalf("seed %d, step %d: %s\ntrace:\n%s", f.seed, f.step, fmt.Sprintf(format, args...), strings.Join(f.trace, "\n"))
}

func (f *flow) content() string { return fmt.Sprintf("s%dr%d", f.step, f.rng.Intn(1000)) }

func (f *flow) path() string { return flowPaths[f.rng.Intn(len(flowPaths))] }

// merged is what the sandbox shows at p: B's entry, or A's.
func (f *flow) merged(p string) *string {
	if v, ok := f.m.s[p]; ok {
		return v
	}
	if v, ok := f.m.a[p]; ok {
		return &v
	}
	return nil
}

func (f *flow) aEntry(p string) *string {
	if v, ok := f.m.a[p]; ok {
		return &v
	}
	return nil
}

func same(x, y *string) bool { return (x == nil) == (y == nil) && (x == nil || *x == *y) }

func (f *flow) exec(command string) {
	f.t.Helper()
	if out, code := run(f.t, f.sb, command); code != 0 {
		f.fail("%s: exit %d\n%s", command, code, out)
	}
}

func (f *flow) agentWrite() {
	p, c := f.path(), f.content()
	f.logf("agent writes %s = %s", p, c)
	f.exec(fmt.Sprintf("mkdir -p %s && printf %%s %s > %s", filepath.Dir(p), c, p))
	f.m.s[p] = &c
}

func (f *flow) agentDelete() {
	p := f.path()
	if f.merged(p) == nil {
		return
	}
	f.logf("agent deletes %s", p)
	f.exec("rm " + p)
	if _, inA := f.m.a[p]; inA {
		f.m.s[p] = nil // a whiteout hides A's file
	} else {
		delete(f.m.s, p)
	}
}

func (f *flow) userEdit() {
	p, c := f.path(), f.content()
	f.logf("user writes %s = %s", p, c)
	write(f.t, filepath.Join(f.ws, p), c)
	f.m.a[p] = c
}

func (f *flow) userDelete() {
	p := f.path()
	if _, ok := f.m.a[p]; !ok {
		return
	}
	f.logf("user deletes %s", p)
	if err := os.Remove(filepath.Join(f.ws, p)); err != nil {
		f.fail("%v", err)
	}
	delete(f.m.a, p)
}

func (f *flow) reviewAndMerge() {
	items, _, err := f.sb.Review()
	if err != nil {
		f.fail("Review: %v", err)
	}

	reviewedA := map[string]*string{}
	reviewedS := map[string]*string{}
	var accepted, rejected []Item
	var desc []string
	for _, it := range items {
		for _, c := range it.Changes {
			if !c.Dir {
				reviewedA[c.Path], reviewedS[c.Path] = f.aEntry(c.Path), f.merged(c.Path)
			}
		}
		switch r := f.rng.Intn(10); {
		case r < 5:
			accepted = append(accepted, it)
			desc = append(desc, "+"+it.Title)
		case r < 7:
			rejected = append(rejected, it)
			desc = append(desc, "-"+it.Title)
		default:
			desc = append(desc, "?"+it.Title)
		}
	}
	f.logf("review: %s", strings.Join(desc, " "))

	// A rejection drops the change from staging at once; the workspace is
	// not touched.
	if err := f.sb.Reject(rejected); err != nil {
		f.fail("Reject: %v", err)
	}
	for _, it := range rejected {
		for _, p := range it.Paths() {
			delete(f.m.s, p)
		}
	}
	f.normalize()
	f.stats["rejected"] += len(rejected)

	// Sometimes a file changes between the review and the merge.
	if f.rng.Intn(4) == 0 {
		if f.rng.Intn(2) == 0 {
			f.userEdit()
		} else {
			f.agentWrite()
		}
	}

	res, err := f.sb.Merge(accepted, f.m.n)
	if err != nil {
		f.fail("Merge: %v", err)
	}
	if len(res.Failed) > 0 {
		f.fail("merge failed: %v", res.Failed)
	}

	// The model: an accepted file whose workspace or staged entry changed
	// since the review is stale; the others are written.
	wantStale := map[string]bool{}
	rec := modelMerge{after: f.m.n, before: map[string]*string{}, afterA: map[string]*string{}}
	for _, it := range accepted {
		stale := false
		for _, c := range it.Changes {
			if !c.Dir && (!same(f.aEntry(c.Path), reviewedA[c.Path]) || !same(f.merged(c.Path), reviewedS[c.Path])) {
				stale = true
			}
		}
		if stale {
			for _, c := range it.Changes {
				if !c.Dir {
					wantStale[c.Path] = true
				}
			}
			continue
		}
		for _, c := range it.Changes {
			if c.Dir {
				continue
			}
			rec.paths = append(rec.paths, c.Path)
			rec.before[c.Path] = f.aEntry(c.Path)
			if v := f.merged(c.Path); v != nil {
				f.m.a[c.Path] = *v
			} else {
				delete(f.m.a, c.Path)
			}
			rec.afterA[c.Path] = f.aEntry(c.Path)
		}
	}
	gotStale := map[string]bool{}
	for _, it := range res.Stale {
		for _, c := range it.Changes {
			if !c.Dir {
				gotStale[c.Path] = true
			}
		}
	}
	for p := range wantStale {
		if !gotStale[p] {
			f.fail("%s changed since the review and must be stale; stale: %v", p, gotStale)
		}
	}
	for p := range gotStale {
		if !wantStale[p] {
			f.fail("%s did not change since the review but came back stale", p)
		}
	}

	if res.Number > 0 {
		f.m.merges = append(f.m.merges, rec)
		f.stats["merges"]++
	}
	f.stats["stale"] += len(wantStale)
	f.normalize()
}

// normalize drops staged entries that match the workspace, as every
// rebuild of B does.
func (f *flow) normalize() {
	for p, v := range f.m.s {
		if same(v, f.aEntry(p)) {
			delete(f.m.s, p)
		}
	}
}

func (f *flow) discard() {
	f.logf("discard")
	if _, err := f.sb.Discard(); err != nil {
		f.fail("Discard: %v", err)
	}
	f.m.s = map[string]*string{}
}

// decide is the answer to a conflict prompt; the model and the prompt agree.
func (f *flow) decide(p string) bool {
	h := fnv.New32a()
	fmt.Fprintf(h, "%d/%d/%s", f.seed, f.step, p)
	return h.Sum32()%2 == 0
}

func (f *flow) conflict(p string, notes, diff []string) bool {
	f.stats["conflicts"]++
	f.asked = append(f.asked, p)
	return f.decide(p)
}

// undo moves rec's paths in the model from expect to want, asking (decide)
// where the user changed them, and returns the paths it restored.
func (f *flow) undo(rec modelMerge, expect, want map[string]*string, wantAsked *[]string) []string {
	var restored []string
	for _, p := range rec.paths {
		cur := f.aEntry(p)
		if same(cur, want[p]) {
			continue
		}
		if !same(cur, expect[p]) {
			*wantAsked = append(*wantAsked, p)
			if !f.decide(p) {
				continue
			}
		}
		if want[p] == nil {
			delete(f.m.a, p)
		} else {
			f.m.a[p] = *want[p]
		}
		restored = append(restored, p)
	}

	return restored
}

func (f *flow) checkAsked(want []string) {
	got := append([]string(nil), f.asked...)
	sort.Strings(got)
	sort.Strings(want)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		f.fail("conflict prompts for %v, want %v", got, want)
	}
}

func (f *flow) revert() {
	_, _, _, err := f.sb.Revert(f.conflict)
	last := len(f.m.merges) - 1
	if last < 0 || f.m.merges[last].undone {
		f.logf("revert (nothing to revert)")
		if err == nil {
			f.fail("revert with nothing to revert succeeded")
		}
		return
	}
	f.logf("revert merge after message %d", f.m.merges[last].after)
	f.stats["reverts"]++
	if err != nil {
		f.fail("Revert: %v", err)
	}

	rec := &f.m.merges[last]
	var wantAsked []string
	for _, p := range f.undo(*rec, rec.afterA, rec.before, &wantAsked) {
		if _, staged := f.m.s[p]; staged {
			continue // the agent staged it again since; the newer version wins
		}
		switch {
		case rec.afterA[p] != nil:
			v := *rec.afterA[p]
			f.m.s[p] = &v
		case f.aEntry(p) != nil:
			f.m.s[p] = nil // the merge deleted it: stage the deletion again
		}
	}
	rec.undone = true
	f.checkAsked(wantAsked)
}

func (f *flow) redo() {
	_, _, _, err := f.sb.Redo(f.conflict)
	last := len(f.m.merges) - 1
	if last < 0 || !f.m.merges[last].undone {
		f.logf("redo (nothing to redo)")
		if err == nil {
			f.fail("redo with nothing to redo succeeded")
		}
		return
	}
	f.logf("redo merge after message %d", f.m.merges[last].after)
	f.stats["redos"]++
	if err != nil {
		f.fail("Redo: %v", err)
	}

	rec := &f.m.merges[last]
	var wantAsked []string
	f.undo(*rec, rec.before, rec.afterA, &wantAsked)
	rec.undone = false
	f.normalize()
	f.checkAsked(wantAsked)
}

func (f *flow) newMessage() {
	f.m.n++
	f.logf("message %d starts", f.m.n)
	if err := f.sb.SnapshotStaged(f.m.n); err != nil {
		f.fail("SnapshotStaged: %v", err)
	}
	snap := map[string]*string{}
	for p, v := range f.m.s {
		snap[p] = v
	}
	f.m.snaps[f.m.n] = snap
}

func (f *flow) rewind() {
	if f.m.n < 1 {
		return
	}
	target := 1 + f.rng.Intn(f.m.n)
	f.logf("rewind to message %d", target)

	if _, _, err := f.sb.Rewind(target, 1, f.conflict); err != nil {
		f.fail("Rewind: %v", err)
	}

	var wantAsked []string
	i := len(f.m.merges) - 1
	for ; i >= 0 && f.m.merges[i].after >= target; i-- {
		if rec := f.m.merges[i]; !rec.undone {
			f.undo(rec, rec.afterA, rec.before, &wantAsked)
		}
	}
	f.stats["merges undone by rewind"] += len(f.m.merges) - (i + 1)
	f.m.merges = f.m.merges[:i+1]
	f.stats["rewinds"]++

	f.m.s = map[string]*string{}
	for p, v := range f.m.snaps[target] {
		f.m.s[p] = v
	}
	for n := range f.m.snaps {
		if n > target {
			delete(f.m.snaps, n)
		}
	}
	f.m.n = target - 1
	f.checkAsked(wantAsked)
}

// check compares the real workspace, the sandbox's view and the review list
// with the model.
func (f *flow) check() {
	f.t.Helper()

	for _, p := range flowPaths {
		data, err := os.ReadFile(filepath.Join(f.ws, p))
		got := (*string)(nil)
		if err == nil {
			s := string(data)
			got = &s
		}
		if !same(got, f.aEntry(p)) {
			f.fail("workspace %s = %v, want %v", p, show(got), show(f.aEntry(p)))
		}
	}

	out, code := run(f.t, f.sb, `for p in a.txt b.txt c.txt d/x.txt; do if [ -f "$p" ]; then printf '%s=%s\n' "$p" "$(cat "$p")"; else echo "$p=<none>"; fi; done`)
	if code != 0 {
		f.fail("reading the sandbox view: %s", out)
	}
	for _, p := range flowPaths {
		want := p + "=<none>"
		if v := f.merged(p); v != nil {
			want = p + "=" + *v
		}
		if !strings.Contains(out, want+"\n") {
			f.fail("the sandbox sees %q, want %q", out, want)
		}
	}

	items, _, err := f.sb.Review()
	if err != nil {
		f.fail("Review: %v", err)
	}
	var got, want []string
	for _, it := range items {
		for _, c := range it.Changes {
			if !c.Dir {
				got = append(got, c.Path)
			}
		}
	}
	for _, p := range flowPaths {
		if !same(f.merged(p), f.aEntry(p)) {
			want = append(want, p)
		}
	}
	sort.Strings(got)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		f.fail("review lists %v, want %v", got, want)
	}
}

func show(s *string) string {
	if s == nil {
		return "<none>"
	}
	return strconv.Quote(*s)
}
