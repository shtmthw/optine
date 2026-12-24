package harnessCore

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/shtmthw/optine/internal/harnessPermissions"
	"github.com/shtmthw/optine/internal/harnessSession"
	"github.com/shtmthw/optine/internal/harnessTools"
)

// limitTestSession is message 3's run on the default window, with its own
// config dir.
func limitTestSession(t *testing.T) *harnessSession.Session {
	t.Helper()

	old := harnessPermissions.AuthPath
	harnessPermissions.AuthPath = filepath.Join(t.TempDir(), "auth.json")
	t.Cleanup(func() { harnessPermissions.AuthPath = old })

	return &harnessSession.Session{UID: "sess-1", ContextLimit: harnessSession.DefaultContextLimit, TotalUserMessages: 3}
}

func bashCall() harnessSession.ToolCall {
	return harnessSession.ToolCall{ID: "c1", Name: "bash", Arguments: map[string]any{"command": "make test"}}
}

// savedPathIn pulls the saved file's path out of a cut result's note.
var savedPathRe = regexp.MustCompile(`The full output is saved at (\S+): `)

func savedPathIn(t *testing.T, result string) string {
	t.Helper()

	m := savedPathRe.FindStringSubmatch(result)
	if m == nil {
		t.Fatalf("result names no saved file:\n%s", result)
	}

	return m[1]
}

// numberedLines is n lines "<prefix>-<i> ..." of width bytes each.
func numberedLines(prefix string, n, width int) string {
	var b strings.Builder
	for i := 1; i <= n; i++ {
		line := fmt.Sprintf("%s-%05d ", prefix, i)
		b.WriteString(line + strings.Repeat(".", max(0, width-len(line)-1)) + "\n")
	}
	return b.String()
}

// The budget is a quarter of the window at 3 bytes a token.
func TestToolResultsBudget(t *testing.T) {
	for _, tc := range []struct{ window, want int }{
		{0, 6144},
		{8192, 6144},
		{32_768, 24_576},
		{131_072, 98_304},
	} {
		if got := toolResultsBudget(tc.window); got != tc.want {
			t.Fatalf("toolResultsBudget(%d) = %d, want %d", tc.window, got, tc.want)
		}
	}
}

func TestLimitToolResultsLeavesResultsThatFit(t *testing.T) {
	sess := limitTestSession(t)

	calls := []harnessSession.ToolCall{bashCall(), {Name: "read_file", Arguments: map[string]any{"path": "a.go"}}, {Name: "web_search"}}
	results := []string{strings.Repeat("b", 3000), strings.Repeat("r", 2000), strings.Repeat("w", 1144)}

	got := limitToolResults(sess, calls, results)
	for i := range results {
		if got[i] != results[i] {
			t.Fatalf("result %d was changed although all of them fit", i)
		}
	}
	if _, err := os.Stat(harnessPermissions.SavedToolOutputRoot()); !os.IsNotExist(err) {
		t.Fatalf("something was saved: %v", err)
	}
}

func TestLimitToolResultsSavesALargeBashOutput(t *testing.T) {
	sess := limitTestSession(t)

	full := "$ make test\n" + numberedLines("log", 1500, 40) + "FAIL: TestSomething\nexit status 1\n"
	got := limitToolResults(sess, []harnessSession.ToolCall{bashCall()}, []string{full})[0]

	if len(got) > toolResultsBudget(sess.ContextLimit) {
		t.Fatalf("cut result is %d bytes, over the budget of %d", len(got), toolResultsBudget(sess.ContextLimit))
	}
	if !strings.HasPrefix(got, "$ make test\nlog-00001 ") || !strings.HasSuffix(got, "FAIL: TestSomething\nexit status 1\n") {
		t.Fatalf("cut result lost its start or its end:\n%s", got)
	}
	if !strings.Contains(got, fmt.Sprintf("bash output was %d bytes in %d lines", len(full), 1503)) {
		t.Fatalf("note does not give the full size:\n%s", got)
	}

	path := savedPathIn(t, got)
	saved, err := os.ReadFile(path)
	if err != nil || string(saved) != full {
		t.Fatalf("saved file does not hold the full output: err=%v, %d of %d bytes", err, len(saved), len(full))
	}

	wantDir := filepath.Join(harnessPermissions.SavedToolOutputRoot(), "sess-1")
	if filepath.Dir(path) != wantDir || !strings.HasPrefix(filepath.Base(path), "m3-bash-") {
		t.Fatalf("saved at %s, want %s/m3-bash-*", path, wantDir)
	}
	if !strings.HasPrefix(wantDir, filepath.Join(filepath.Dir(harnessPermissions.AuthPath), "savedToolOutput")) {
		t.Fatalf("saved outside <config dir>/savedToolOutput: %s", wantDir)
	}

	for p, want := range map[string]os.FileMode{path: 0o600, wantDir: 0o700} {
		info, err := os.Stat(p)
		if err != nil || (runtime.GOOS != "windows" && info.Mode().Perm() != want) { // Windows has no mode bits
			t.Fatalf("%s: mode %v err %v, want %v", p, info.Mode().Perm(), err, want)
		}
	}

	// The head is cut at a line break.
	head := got[:strings.Index(got, "\n[... ")]
	for _, line := range strings.Split(head, "\n") {
		if !strings.Contains(full, line+"\n") {
			t.Fatalf("head line %q is not a whole line of the output", line)
		}
	}
}

// A large read_file result is paged at a line, and reading on from the given
// start_line continues exactly there.
func TestLimitToolResultsPagesALargeReadFile(t *testing.T) {
	sess := limitTestSession(t)

	path := filepath.Join(t.TempDir(), "big.go")
	if err := os.WriteFile(path, []byte(numberedLines("line", 3000, 40)), 0o644); err != nil {
		t.Fatal(err)
	}

	// read_file itself returns lines 101-2100 with its own 2000-line note.
	args := map[string]any{"path": path, "start_line": float64(101)}
	full, err := harnessTools.ReadFile(path, 101, 0)
	if err != nil {
		t.Fatal(err)
	}

	got := limitToolResults(sess, []harnessSession.ToolCall{{Name: "read_file", Arguments: args}}, []string{full})[0]

	if len(got) > toolResultsBudget(sess.ContextLimit) {
		t.Fatalf("paged result is %d bytes, over the budget", len(got))
	}
	m := regexp.MustCompile(`\[read_file: showing lines 101-(\d+); the rest was left out to fit the context window, call read_file again with start_line=(\d+) to read on\]\n$`).FindStringSubmatch(got)
	if m == nil {
		t.Fatalf("paged result does not end with the paging note:\n%s", got[len(got)-300:])
	}
	if strings.Contains(got, "2000-line limit") {
		t.Fatal("read_file's own note was kept next to the new one")
	}

	var last, next int
	fmt.Sscan(m[1], &last)
	fmt.Sscan(m[2], &next)
	body := got[:strings.Index(got, "\n[read_file: ")]
	if lines := strings.Split(strings.TrimSuffix(body, "\n"), "\n"); len(lines) != last-100 || next != last+1 ||
		!strings.HasPrefix(lines[0], "line-00101 ") || !strings.HasPrefix(lines[len(lines)-1], fmt.Sprintf("line-%05d ", last)) {
		t.Fatalf("paged body has %d lines, %q..%q, note says 101-%d next %d", len(lines), lines[0], lines[len(lines)-1], last, next)
	}

	onward, err := harnessTools.ReadFile(path, next, 0)
	if err != nil || !strings.HasPrefix(onward, fmt.Sprintf("line-%05d ", next)) {
		t.Fatalf("reading on from start_line=%d does not continue at line %d: %q", next, next, onward[:min(40, len(onward))])
	}

	if _, err := os.Stat(harnessPermissions.SavedToolOutputRoot()); !os.IsNotExist(err) {
		t.Fatal("a paged read_file result was saved too")
	}
}

func TestLimitToolResultsSavesAReadFileLineTooLongToPage(t *testing.T) {
	sess := limitTestSession(t)

	full := strings.Repeat("m", 50_000) + "\n"
	call := harnessSession.ToolCall{Name: "read_file", Arguments: map[string]any{"path": "dist/app.min.js"}}
	got := limitToolResults(sess, []harnessSession.ToolCall{call}, []string{full})[0]

	if len(got) > toolResultsBudget(sess.ContextLimit) {
		t.Fatalf("cut result is %d bytes", len(got))
	}
	if saved, err := os.ReadFile(savedPathIn(t, got)); err != nil || string(saved) != full {
		t.Fatalf("long line not saved in full: %v", err)
	}
}

func TestLimitToolResultsDoesNotSaveSavedOutputAgain(t *testing.T) {
	sess := limitTestSession(t)

	path, err := saveToolOutput(sess, "bash", strings.Repeat("z", 50_000))
	if err != nil {
		t.Fatal(err)
	}

	call := harnessSession.ToolCall{Name: "read_file", Arguments: map[string]any{"path": path}}
	got := limitToolResults(sess, []harnessSession.ToolCall{call}, []string{strings.Repeat("z", 50_000)})[0]

	if len(got) > toolResultsBudget(sess.ContextLimit) || !strings.Contains(got, "use bash to read parts of "+path) {
		t.Fatalf("result is %d bytes without the bash note:\n%s", len(got), got)
	}
	entries, _ := os.ReadDir(filepath.Dir(path))
	if len(entries) != 1 {
		t.Fatalf("the saved output was saved again: %d files", len(entries))
	}
}

// edit_file and write_file results are never cut, whatever their size.
func TestLimitToolResultsLeavesEditAndWriteResults(t *testing.T) {
	sess := limitTestSession(t)

	edit := "EDIT_OK path=/w/a.go dir=/w file=a.go lines=1-400 ...\n" + strings.Repeat("e", 20_000)
	write := "WRITE_OK path=/w/b.go dir=/w file=b.go lines=900 ...\n" + strings.Repeat("w", 20_000)
	calls := []harnessSession.ToolCall{{Name: "edit_file"}, {Name: "write_file"}}

	got := limitToolResults(sess, calls, []string{edit, write})
	if got[0] != edit || got[1] != write {
		t.Fatal("an edit_file or write_file result was cut")
	}
}

func TestLimitToolResultsSharesTheBudgetAcrossCalls(t *testing.T) {
	sess := limitTestSession(t)
	budget := toolResultsBudget(sess.ContextLimit)

	calls := []harnessSession.ToolCall{bashCall(), bashCall(), bashCall(), bashCall()}
	results := []string{strings.Repeat("a", 500), numberedLines("big1", 1000, 50), strings.Repeat("c", 800), numberedLines("big2", 600, 50)}

	got := limitToolResults(sess, calls, results)

	if got[0] != results[0] || got[2] != results[2] {
		t.Fatal("a small result was cut")
	}
	share := (budget - 500 - 800) / 2
	total := 0
	for i, r := range got {
		total += len(r)
		// Line-break cuts can land a little under the share, never over.
		if (i == 1 || i == 3) && (len(r) > share || len(r) < share*9/10 || !strings.Contains(r, "The full output is saved at")) {
			t.Fatalf("oversized result %d is %d bytes, want its share of %d and saved", i, len(r), share)
		}
	}
	if total > budget {
		t.Fatalf("results take %d bytes together, over the budget of %d", total, budget)
	}
}

func TestLimitToolResultsKeepsAFloorPerResult(t *testing.T) {
	sess := limitTestSession(t)

	var calls []harnessSession.ToolCall
	var results []string
	for i := 0; i < 12; i++ {
		calls = append(calls, bashCall())
		results = append(results, numberedLines(fmt.Sprint("out", i), 400, 50))
	}

	for i, r := range limitToolResults(sess, calls, results) {
		if len(r) > minToolResultShare || len(r) < minToolResultShare*8/10 {
			t.Fatalf("result %d is %d bytes, want close to the floor of %d", i, len(r), minToolResultShare)
		}
		savedPathIn(t, r)
	}
}

func TestLimitToolResultsWithoutAConfigDir(t *testing.T) {
	sess := limitTestSession(t)
	harnessPermissions.AuthPath = ""

	got := limitToolResults(sess, []harnessSession.ToolCall{bashCall()}, []string{numberedLines("x", 2000, 40)})[0]
	if len(got) > toolResultsBudget(sess.ContextLimit) || !strings.Contains(got, "The rest could not be saved: the optine config folder is unavailable") {
		t.Fatalf("result is %d bytes:\n%s", len(got), got)
	}
}

func TestSaveToolOutputStaysInTheSessionFolder(t *testing.T) {
	sess := limitTestSession(t)
	sess.UID = "../../escape"

	path, err := saveToolOutput(sess, "../../../etc/passwd", "data")
	if err != nil {
		t.Fatal(err)
	}

	root := harnessPermissions.SavedToolOutputRoot()
	if rel, err := filepath.Rel(root, path); err != nil || strings.HasPrefix(rel, "..") || strings.Count(rel, string(filepath.Separator)) != 1 {
		t.Fatalf("saved at %s, outside a session folder of %s", path, root)
	}
}

// Cutting never splits a UTF-8 character and never goes over the limit.
func TestHeadAndTailKeepsUTF8Whole(t *testing.T) {
	text := strings.Repeat("日本語のログ é ✓\n", 2000)
	note := func(head, tail int) string { return fmt.Sprintf("\n[cut %d %d]\n", head, tail) }

	for limit := 0; limit <= 3000; limit += 7 {
		got := headAndTail(text, limit, note)
		if !utf8.ValidString(got) {
			t.Fatalf("limit %d: split a character", limit)
		}
		if limit >= 40 && len(got) > limit {
			t.Fatalf("limit %d: %d bytes", limit, len(got))
		}
	}
}

func TestForgetSavedToolOutputFrom(t *testing.T) {
	sess := limitTestSession(t)

	saved := map[int]string{}
	for _, n := range []int{1, 2, 3, 10, 21} {
		sess.TotalUserMessages = n
		path, err := saveToolOutput(sess, "bash", fmt.Sprint("output of message ", n))
		if err != nil {
			t.Fatal(err)
		}
		saved[n] = path
	}
	dir := filepath.Dir(saved[1])
	other := filepath.Join(dir, "notes.txt")
	if err := os.WriteFile(other, []byte("not saved output"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := ForgetSavedToolOutputFrom("sess-1", 3); err != nil {
		t.Fatal(err)
	}

	for n, path := range saved {
		_, err := os.Stat(path)
		if gone := os.IsNotExist(err); gone != (n >= 3) {
			t.Fatalf("message %d's output: gone=%v after forgetting from 3", n, gone)
		}
	}
	if _, err := os.Stat(other); err != nil {
		t.Fatal("a file that is not saved output was removed")
	}

	if err := ForgetSavedToolOutputFrom("never-saved", 1); err != nil {
		t.Fatalf("a session with nothing saved: %v", err)
	}
}

func TestLargeToolResultIsCutInEveryLoop(t *testing.T) {
	// An unknown tool's result repeats its name.
	longName := strings.Repeat("y", 40_000)

	for _, loop := range midRunLoops {
		t.Run(loop.name, func(t *testing.T) {
			old := harnessPermissions.AuthPath
			harnessPermissions.AuthPath = filepath.Join(t.TempDir(), "auth.json")
			t.Cleanup(func() { harnessPermissions.AuthPath = old })

			log := recordingServer(t, loop.urlVar, func(call int) string {
				if call == 1 {
					return strings.Replace(loop.toolCall(), unknownTool, longName, 1)
				}
				return loop.final()
			})

			sess := twoTurnSession(t, loop.kind)
			if out, err := loop.run(sess, nil); err != nil || out != "done" {
				t.Fatalf("run: out=%q err=%v", out, err)
			}

			var result *harnessSession.Message
			for i := range sess.Messages {
				if msg := &sess.Messages[i]; msg.Role == "tool" || msg.Kind == harnessSession.KindToolResult {
					result = msg
				}
			}
			if result == nil {
				t.Fatal("no tool result in the history")
			}
			if len(result.Content) > toolResultsBudget(sess.ContextLimit) {
				t.Fatalf("history holds a %d-byte tool result", len(result.Content))
			}

			fullResult := fmt.Sprintf("unknown tool %q requested", longName)
			saved, err := os.ReadFile(savedPathIn(t, result.Content))
			if err != nil || string(saved) != fullResult {
				t.Fatalf("saved file does not hold the full result: %v", err)
			}

			// The next request carries the cut result, not the full one.
			var req struct {
				Messages []struct {
					Content string `json:"content"`
				} `json:"messages"`
			}
			if err := json.Unmarshal([]byte(log.all()[1]), &req); err != nil {
				t.Fatal(err)
			}
			sawPreview := false
			for _, msg := range req.Messages {
				if strings.Contains(msg.Content, fullResult) {
					t.Fatal("the next request carries the full tool result")
				}
				sawPreview = sawPreview || strings.Contains(msg.Content, "The full output is saved at")
			}
			if !sawPreview {
				t.Fatal("the next request does not carry the cut result")
			}
		})
	}
}

// When only read_file's own note pushes a result over the budget, the cut
// must not count the note's line break, or the next start_line skips a line.
func TestLimitToolResultsPagesExactlyAroundReadFileOwnNote(t *testing.T) {
	sess := limitTestSession(t)
	budget := toolResultsBudget(sess.ContextLimit)
	const start = 101
	note := "\n[read_file: showing lines 101-2100; the request was over the 2000-line limit, 5000 line(s) truncated; more lines follow, call read_file again with start_line=2101]\n"

	for size := budget - 400; size <= budget; size++ {
		// Whole lines of 40 bytes, then one shorter line, size bytes in all.
		body := numberedLines("line", (size-20)/40, 40)
		body += fmt.Sprintf("tail-%0*d\n", size-len(body)-6, 0)
		result := body + note
		if len(result) <= budget {
			continue
		}

		call := harnessSession.ToolCall{Name: "read_file", Arguments: map[string]any{"path": "big.go", "start_line": float64(start)}}
		got := limitToolResults(sess, []harnessSession.ToolCall{call}, []string{result})[0]

		m := regexp.MustCompile(`\[read_file: showing lines 101-(\d+); .* start_line=(\d+) to read on\]\n$`).FindStringSubmatch(got)
		if m == nil {
			t.Fatalf("body %d bytes: no paging note:\n%s", size, got[max(0, len(got)-200):])
		}
		var last, next int
		fmt.Sscan(m[1], &last)
		fmt.Sscan(m[2], &next)

		kept := strings.Split(strings.TrimSuffix(got[:strings.Index(got, "\n[read_file: ")], "\n"), "\n")
		if slices.Contains(kept, "") || last != start+len(kept)-1 || next != last+1 || !strings.HasPrefix(body, strings.Join(kept, "\n")+"\n") {
			t.Fatalf("body %d bytes: kept %d lines (blank line: %v) but the note says %d-%d, next %d", size, len(kept), slices.Contains(kept, ""), start, last, next)
		}
	}
}
