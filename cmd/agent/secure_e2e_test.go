package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"testing"

	"github.com/shtmthw/optine/internal/harnessSandbox"
)

// TestEndToEndSecureMode is the same for Secure Mode: /sandb turns it on, what
// the model does is staged and reaches the workspace only through /review and
// /merge, and even a command the user approved gets at nothing outside.
func TestEndToEndSecureMode(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and runs the whole program")
	}
	if _, _, err := harnessSandbox.Check(); err != nil {
		if os.Getenv("OPTINE_REQUIRE_SECURE") != "" {
			t.Fatal(err)
		}
		t.Skip(err)
	}

	bin := build(t)
	home, ws, outside := t.TempDir(), t.TempDir(), t.TempDir()
	useSetup(t, home)
	eol := "\n"
	if runtime.GOOS == "windows" {
		eol = "\r\n"
	}
	original := "alpha" + eol + "beta" + eol
	write(t, filepath.Join(ws, "notes.txt"), original)
	write(t, filepath.Join(ws, "old.txt"), "old\n")
	write(t, filepath.Join(outside, "private.txt"), "outside-secret\n")
	secret := filepath.ToSlash(filepath.Join(outside, "private.txt"))
	real, err := filepath.EvalSymlinks(ws)
	if err != nil {
		t.Fatal(err)
	}
	here := regexp.QuoteMeta(filepath.Base(real))

	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "hello from the site\n")
	}))
	t.Cleanup(site.Close)

	steps := []step{
		// The workspace is there, at its own path.
		{tool: "bash", args: map[string]any{"command": "pwd && ls && cat '" + filepath.ToSlash(real) + "/notes.txt'"}, result: here + `\n(.|\n)*notes\.txt(.|\n)*alpha\r?\nbeta(.|\n)*\[exit code 0\]`},
		{tool: "edit_file", args: map[string]any{"path": "notes.txt", "old_string": "alpha", "new_string": "ALPHA"}, result: `^EDIT_OK `},
		{tool: "bash", args: map[string]any{"command": "mkdir -p out && cat notes.txt > out/copy.txt && rm old.txt && ls"}, result: `out(.|\n)*\[exit code 0\]`,
			about: `askedbecauseitdeletes`, answer: "y"},
		{tool: "read_file", args: map[string]any{"path": "out/copy.txt"}, result: `ALPHA\r?\nbeta`,
			about: `Wantstoreadfile`, answer: "y"},
		{tool: "bash", args: map[string]any{"command": "perl -e 'print 6*7'"}, result: `^42\n\[exit code 0\]`,
			about: `askedbecauseitrunsaprogram`, answer: "y"},
		// Approved by the user, and still out of reach.
		{tool: "bash", args: map[string]any{"command": "cat '" + secret + "'"}, result: `\[exit code [1-9]`,
			about: `askedbecauseittouches`, answer: "y"},
		// The network is the proxy, which asks about the host.
		{tool: "bash", args: map[string]any{"command": "curl -sS " + site.URL + "/hello"}, result: `hello from the site(.|\n)*\[exit code 0\]`,
			about: `askedbecauseitusesthenetwork`, answer: "y", network: `sandboxedbashwantstoreach127.0.0.1`},
	}
	model := serveModel(t, steps)

	tty := start(t, bin, ws, home)
	tty.expect("Type/")
	tty.command("/local")
	tty.expect("Localprovider")
	tty.send("\r")
	tty.expect("Model❯standin:latest")
	tty.send("\r")
	tty.expect("esctwicetointerrupt")
	tty.command("/sandb")
	tty.expect("SecureModeison")
	tty.command("please change the notes")
	tty.follow(steps)
	model.check(t, steps)

	// Nothing has reached the workspace yet.
	checkFiles(t, ws, map[string]string{"notes.txt": original, "old.txt": "old\n", "out/copy.txt": ""})

	tty.command("/review")
	tty.expect(`\[e\]decideeach`)
	tty.send("e\r")
	for _, title := range []string{"notes.txt", "old.txt", "out/copy.txt"} {
		tty.expect(`Acceptorreject` + regexp.QuoteMeta(title))
		tty.expect(`\[y\]accept`)
		tty.send("y\r")
	}
	tty.expect("/merge")
	checkFiles(t, ws, map[string]string{"notes.txt": original, "old.txt": "old\n", "out/copy.txt": ""})
	tty.command("/merge")
	tty.expect(`\[m\]mergenow`)
	tty.send("m\r")
	tty.expect("merged")
	merged := map[string]string{"notes.txt": "ALPHA" + eol + "beta" + eol, "old.txt": "", "out/copy.txt": "ALPHA" + eol + "beta" + eol}
	checkFiles(t, ws, merged)

	tty.command("/revert")
	tty.expect("merge#1undone")
	checkFiles(t, ws, map[string]string{"notes.txt": original, "old.txt": "old\n", "out/copy.txt": ""})
	tty.command("/redo")
	tty.expect("merge#1appliedagain")
	checkFiles(t, ws, merged)
	tty.quit()

	// The session comes back in Secure Mode.
	tty = start(t, bin, ws, home)
	tty.expect("Type/")
	tty.command("/resume")
	tty.expect("resumingsession")
	tty.expect("ALL-STEPS-DONE")
	tty.command("/merge")
	tty.expect("Nothingisstaged")
	tty.quit()
}
