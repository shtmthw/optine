package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/shtmthw/optine/internal/harnessSandbox"
)

// The end-to-end test builds optine, starts it in a real terminal (a pty, or
// a pseudo console on Windows) and works through a session the way a user
// does: start on a local model, send a request, answer the approval prompts,
// undo and redo the changes, quit and resume. Only the model is a stand-in, an
// Ollama server that asks for a fixed list of tool calls.

func TestMain(m *testing.M) {
	if code, ok := harnessSandbox.RunHelper(os.Args[1:]); ok {
		os.Exit(code)
	}
	os.Exit(m.Run())
}

const e2eModel = "standin:latest"

// terminal is a running program and the terminal it draws in.
type terminal struct {
	in     io.Writer
	out    io.Reader
	resize func(cols, rows int) error
	wait   func() (exitCode int, err error)
	kill   func()
}

const cols, rows = 160, 50

// step is one tool call the stand-in model makes. result must match what
// optine sends back for it.
type step struct {
	tool   string
	args   map[string]any
	result string // regexp
	// When optine has to ask: what its question mentions first, without white
	// space, and the answer to type. A question that is not expected here
	// stops the test, since nobody answers it.
	about, answer string
	network       string // the same for the proxy's question, which gets a yes
}

func TestEndToEnd(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and runs the whole program")
	}

	bin := build(t)
	home, ws, outside := t.TempDir(), t.TempDir(), t.TempDir()
	eol := "\n"
	if runtime.GOOS == "windows" {
		eol = "\r\n" // what git checks out there
	}
	original := "alpha" + eol + "beta" + eol + "gamma" + eol
	write(t, filepath.Join(ws, "notes.txt"), original)
	write(t, filepath.Join(ws, ".env"), "KEY=hunter2\n")
	write(t, filepath.Join(outside, "private.txt"), "outside-secret\n")
	secret := filepath.ToSlash(filepath.Join(outside, "private.txt"))

	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "hello from the site\n")
	}))
	t.Cleanup(site.Close)

	steps := []step{
		// Reading in the workspace needs no approval.
		{tool: "bash", args: map[string]any{"command": "ls && cat notes.txt | grep -n beta"}, result: `notes\.txt(.|\n)*2:beta(.|\n)*\[exit code 0\]`},
		{tool: "read_file", args: map[string]any{"path": "notes.txt"}, result: `alpha\r?\nbeta\r?\ngamma`},
		// Written over two lines with \n, as models do.
		{tool: "edit_file", args: map[string]any{"path": "notes.txt", "old_string": "alpha\nbeta", "new_string": "ALPHA\nBETA\nextra"}, result: `^EDIT_OK `},
		// A directory that was not there when optine started is asked about.
		{tool: "write_file", args: map[string]any{"path": "sub/dir/new file.txt", "content": "created\n"}, result: `^WRITE_OK `,
			about: `Wantstocreateafile`, answer: "y"},
		{tool: "bash", args: map[string]any{"command": `cd sub/dir && cat "new file.txt" > 'cópy.txt' 2>/dev/null`}, result: `\[exit code 0\]`},
		// A program is asked about, then runs with a usable environment.
		{tool: "bash", args: map[string]any{"command": "go env GOOS > goos.txt"}, result: `\[exit code 0\]`,
			about: `askedbecauseitrunsaprogram`, answer: "y"},
		// The network goes through optine's proxy, which asks about the host.
		{tool: "bash", args: map[string]any{"command": "curl -sS " + site.URL + "/hello"}, result: `hello from the site(.|\n)*\[exit code 0\]`,
			about: `askedbecauseitusesthenetwork`, answer: "y", network: `bashwantstoreach127.0.0.1`},
		// Refused by the user, refused by the policy.
		{tool: "bash", args: map[string]any{"command": "cat '" + secret + "'"}, result: `the user denied this command: touches .*private\.txt`,
			about: `askedbecauseittouches`, answer: "n"},
		{tool: "bash", args: map[string]any{"command": "cat .env"}, result: `denied: touches a sensitive path`},
		{tool: "bash", args: map[string]any{"command": "echo $(whoami)"}, result: `^denied: `},
	}

	model := serveModel(t, steps)

	// First run: a new session.
	tty := start(t, bin, ws, home)
	tty.expect("Type/")
	tty.command("/local")
	tty.expect("Localprovider")
	tty.send("\r")
	tty.expect("Model❯standin:latest")
	tty.send("\r")
	tty.expect("esctwicetointerrupt")
	tty.command("please change the notes")
	tty.follow(steps)
	model.check(t, steps)

	edited := "ALPHA" + eol + "BETA" + eol + "extra" + eol + "gamma" + eol
	files := map[string]string{
		"notes.txt":            edited,
		"goos.txt":             runtime.GOOS + "\n",
		"sub/dir/new file.txt": "created\n",
		"sub/dir/cópy.txt":     "created\n",
	}
	checkFiles(t, ws, files)

	tty.command("/revert")
	tty.expect("Reverted:sub/dir/newfile.txt")
	checkFiles(t, ws, map[string]string{"notes.txt": original, "goos.txt": "", "sub/dir/new file.txt": "", "sub/dir/cópy.txt": ""})
	tty.command("/redo")
	tty.expect("Redone:sub/dir/newfile.txt")
	checkFiles(t, ws, files)
	tty.quit()

	// Second run: the saved session comes back.
	tty = start(t, bin, ws, home)
	tty.expect("Type/")
	tty.command("/resume")
	tty.expect("resumingsession")
	tty.expect("ALL-STEPS-DONE")
	tty.command("still there?")
	tty.expect("AGAIN-DONE")
	tty.quit()

	checkAudit(t, home)
}

// build compiles optine and returns the program.
func build(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "optine")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}

	return bin
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// checkFiles compares files below dir; "" means the file must not exist.
func checkFiles(t *testing.T, dir string, want map[string]string) {
	t.Helper()
	for rel, content := range want {
		got, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel)))
		if content == "" {
			if !os.IsNotExist(err) {
				t.Errorf("%s should not exist: %v %q", rel, err, got)
			}
			continue
		}
		if err != nil || string(got) != content {
			t.Errorf("%s = %q, %v; want %q", rel, got, err, content)
		}
	}
}

// checkAudit looks for the decisions in the audit log, wherever this system
// keeps the config dir.
func checkAudit(t *testing.T, home string) {
	t.Helper()
	var log string
	_ = filepath.WalkDir(home, func(path string, _ os.DirEntry, _ error) error {
		if filepath.Base(path) == "audit.jsonl" {
			data, _ := os.ReadFile(path)
			log += string(data)
		}
		return nil
	})
	for _, want := range []string{`"command":"go env GOOS \u003e goos.txt"`, `"decision":"allow","by":"user"`, `"decision":"deny","by":"user"`, `"decision":"deny","by":"policy"`, `"command":"network GET 127.0.0.1:`} {
		if !strings.Contains(log, want) {
			t.Errorf("the audit log has no %s:\n%s", want, log)
		}
	}
}

// screen drives a terminal and keeps everything it printed.
type screen struct {
	t    *testing.T
	term *terminal

	mu      sync.Mutex
	raw     strings.Builder
	printed time.Time // when something was last printed
	seen    int       // how much of text() expect has matched
}

func start(t *testing.T, bin, dir, home string) *screen {
	t.Helper()

	var env []string
	for _, kv := range os.Environ() {
		switch name, _, _ := strings.Cut(kv, "="); strings.ToUpper(name) {
		case "HOME", "USERPROFILE", "APPDATA", "LOCALAPPDATA", "XDG_CONFIG_HOME", "TERM", "GOFLAGS":
		default:
			env = append(env, kv)
		}
	}
	env = append(env, "HOME="+home, "USERPROFILE="+home,
		"APPDATA="+filepath.Join(home, "AppData", "Roaming"), "LOCALAPPDATA="+filepath.Join(home, "AppData", "Local"),
		"TERM=xterm-256color")

	term, err := startInTerminal(bin, dir, env)
	if err != nil {
		t.Fatalf("starting optine in a terminal: %v", err)
	}
	t.Cleanup(term.kill)

	s := &screen{t: t, term: term}
	go func() {
		buf := make([]byte, 32*1024)
		for {
			n, err := term.out.Read(buf)
			s.mu.Lock()
			s.raw.Write(buf[:n])
			s.printed = time.Now()
			s.mu.Unlock()
			// Programs ask a terminal where its cursor is, to see if it
			// answers questions at all. Every real one does.
			if bytes.Contains(buf[:n], []byte("\x1b[6n")) {
				_, _ = io.WriteString(term.in, "\x1b[1;1R")
			}
			if err != nil {
				return
			}
		}
	}()

	return s
}

func (s *screen) send(keys string) {
	s.t.Helper()
	// Key by key: a whole line at once can arrive while the screen is still
	// changing over from the last one.
	for _, r := range keys {
		if _, err := io.WriteString(s.term.in, string(r)); err != nil {
			s.t.Fatalf("typing %q: %v", keys, err)
		}
		time.Sleep(15 * time.Millisecond)
	}
}

// command types a line for optine once the last one is dealt with: until then
// enter does nothing, though its result can be on screen. While optine is busy
// a spinner turns, so nothing printed for a while means that it is ready.
func (s *screen) command(line string) {
	s.t.Helper()
	const quiet = 700 * time.Millisecond
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		s.mu.Lock()
		waited := time.Since(s.printed)
		s.mu.Unlock()
		if waited > quiet {
			break
		}
	}
	s.send(line + "\r")
}

// text is what was printed, without escape codes and white space: a terminal
// may skip over blanks with cursor moves instead of printing them.
func (s *screen) text() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.Join(strings.Fields(ansi.Strip(s.raw.String())), "")
}

// expect waits until want, a regexp without white space, is printed after
// what the last expect matched.
//
// A terminal is only sent what changed. When one question follows another
// within a frame, their buttons are the same and are not printed again, so
// every second the window is resized a little: that prints all of it.
func (s *screen) expect(want string) {
	s.t.Helper()
	re := regexp.MustCompile(want)
	start := time.Now()
	deadline, resizes := start.Add(90*time.Second), 0
	for ; ; time.Sleep(50 * time.Millisecond) {
		if time.Since(start) > time.Duration(resizes+1)*time.Second {
			resizes++
			if err := s.term.resize(cols-resizes%2, rows); err != nil {
				s.t.Fatalf("resizing the terminal: %v", err)
			}
		}
		text := s.text()
		if at := re.FindStringIndex(text[min(s.seen, len(text)):]); at != nil {
			s.seen += at[1]
			return
		}
		if time.Now().After(deadline) {
			s.t.Fatalf("%q never appeared. Printed since the last match:\n%s", want, text[min(s.seen, len(text)):])
		}
	}
}

// follow answers optine's questions about steps, until the last one is done.
func (s *screen) follow(steps []step) {
	s.t.Helper()
	for _, st := range steps {
		if st.answer != "" {
			// The buttons on screen can still be the last question's.
			s.expect(st.about)
			s.expect(`\[y\]once`)
			s.send(st.answer + "\r")
		}
		if st.network != "" {
			s.expect(st.network)
			s.expect(`\[y\]once`)
			s.send("y\r")
		}
	}
	s.expect("ALL-STEPS-DONE")
}

func (s *screen) quit() {
	s.t.Helper()
	s.command("/quit")

	done := make(chan error, 1)
	go func() {
		code, err := s.term.wait()
		if err == nil && code != 0 {
			err = fmt.Errorf("exit code %d", code)
		}
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			s.t.Fatalf("/quit: %v\n%s", err, s.text())
		}
	case <-time.After(30 * time.Second):
		s.t.Fatalf("/quit did not end optine:\n%s", s.text())
	}
}

// standIn answers like an Ollama server with one model that supports tools.
type standIn struct {
	steps []step

	mu  sync.Mutex
	got []string // the result of each step's tool call
}

// serveModel runs the stand-in at Ollama's address, or skips the test when
// that is taken.
func serveModel(t *testing.T, steps []step) *standIn {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:11434")
	if err != nil {
		t.Skipf("Ollama's port is taken, so the stand-in model cannot run: %v", err)
	}
	model := &standIn{steps: steps}
	srv := &http.Server{Handler: model}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	return model
}

// check compares what came back for every step.
func (s *standIn) check(t *testing.T, steps []step) {
	t.Helper()
	results := s.results()
	for i, got := range results {
		if !regexp.MustCompile(steps[i].result).MatchString(got) {
			t.Errorf("step %d, %s %v:\ngot  %q\nwant %s", i+1, steps[i].tool, steps[i].args, got, steps[i].result)
		}
		if strings.Contains(got, "hunter2") || strings.Contains(got, "outside-secret") {
			t.Errorf("step %d leaked a file it may not read: %q", i+1, got)
		}
	}
	if len(results) != len(steps) {
		t.Fatalf("%d of %d tool calls came back", len(results), len(steps))
	}
}

func (s *standIn) results() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.got...)
}

func (s *standIn) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	reply := func(v any) { _ = json.NewEncoder(w).Encode(v) }

	switch r.URL.Path {
	case "/api/tags":
		reply(map[string]any{"models": []any{map[string]any{"name": e2eModel}}})
	case "/api/show":
		reply(map[string]any{"capabilities": []string{"completion", "tools"}})
	case "/api/ps":
		reply(map[string]any{"models": []any{map[string]any{"name": e2eModel, "context_length": 32768}}})
	case "/api/chat":
		var req struct {
			Messages []struct{ Role, Content string }
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		reply(map[string]any{"message": s.next(req.Messages), "done": true})
	default:
		http.NotFound(w, r)
	}
}

// next makes the call after the ones the history already has results for.
func (s *standIn) next(messages []struct{ Role, Content string }) map[string]any {
	if len(messages) == 0 { // optine loading the model
		return map[string]any{"role": "assistant", "content": ""}
	}

	var results []string
	for _, m := range messages {
		if m.Role == "tool" {
			results = append(results, m.Content)
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if len(results) > len(s.got) {
		s.got = results
	}
	if n := len(results); n < len(s.steps) {
		return map[string]any{"role": "assistant", "content": "", "tool_calls": []any{
			map[string]any{"function": map[string]any{"name": s.steps[n].tool, "arguments": s.steps[n].args}},
		}}
	}
	if last := messages[len(messages)-1]; strings.Contains(last.Content, "still there?") {
		return map[string]any{"role": "assistant", "content": "AGAIN-DONE"}
	}

	return map[string]any{"role": "assistant", "content": "ALL-STEPS-DONE"}
}
