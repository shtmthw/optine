package harnessSandbox

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mattthew/optine/internal/harnessPermissions"
	"github.com/mattthew/optine/internal/harnessProxy"
)

// The test binary is bind-mounted into the sandbox as the network relay, the
// way the optine binary is in production.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == harnessProxy.RelayArg {
		os.Exit(harnessProxy.Relay(os.Args[2:]))
	}
	os.Exit(m.Run())
}

// withConfig points the optine config dir at a temp dir with no extra
// read-only paths, so tests never touch the real config or depend on home.
func withConfig(t *testing.T) string {
	t.Helper()
	cfg := t.TempDir()
	old := harnessPermissions.AuthPath
	harnessPermissions.AuthPath = filepath.Join(cfg, "auth.json")
	t.Cleanup(func() {
		harnessPermissions.AuthPath = old
		Deactivate()
	})
	if err := os.WriteFile(filepath.Join(cfg, SandboxConfigName), []byte(`{"readOnly": []}`), 0o600); err != nil {
		t.Fatal(err)
	}
	return cfg
}

// newSandbox enables Secure Mode over a fresh workspace holding files, or
// skips when this machine cannot run the sandbox.
func newSandbox(t *testing.T, files map[string]string) (*Sandbox, string) {
	t.Helper()
	withConfig(t)
	if _, _, err := Check(); err != nil {
		t.Skipf("secure mode unavailable here: %v", err)
	}

	ws := t.TempDir()
	for rel, content := range files {
		p := filepath.Join(ws, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	sb, err := Enable("sess-test", ws)
	if err != nil {
		t.Fatalf("Enable: %v", err)
	}
	// overlayfs leaves its work dir with mode 000, which t.TempDir cannot remove.
	t.Cleanup(func() { removeTree(sb.Dir) })
	return sb, sb.Root
}

func run(t *testing.T, sb *Sandbox, command string) (string, int) {
	t.Helper()
	return sb.Exec(context.Background(), command, 30*time.Second)
}

func readFile(t *testing.T, p string) string {
	t.Helper()
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestSecureReadsWorkspace(t *testing.T) {
	sb, _ := newSandbox(t, map[string]string{"hello.txt": "hi\n", "dir/a.txt": "a\n"})

	out, code := run(t, sb, "cat hello.txt && ls dir && pwd")
	if code != 0 || !strings.Contains(out, "hi") || !strings.Contains(out, "a.txt") || !strings.Contains(out, sb.Root) {
		t.Fatalf("read-only commands should work in the sandbox: code=%d\n%s", code, out)
	}
}

// Writes, appends and deletes land in B; A is untouched; B persists across
// commands, so the next command sees the agent's own changes.
func TestSecureWritesAreStaged(t *testing.T) {
	sb, ws := newSandbox(t, map[string]string{"hello.txt": "hi\n", "gone.txt": "bye\n"})

	if out, code := run(t, sb, "echo new > new.txt && echo more >> hello.txt && rm gone.txt"); code != 0 {
		t.Fatalf("staging writes failed: %d\n%s", code, out)
	}

	if _, err := os.Stat(filepath.Join(ws, "new.txt")); !os.IsNotExist(err) {
		t.Fatalf("new.txt reached the workspace: %v", err)
	}
	if got := readFile(t, filepath.Join(ws, "hello.txt")); got != "hi\n" {
		t.Fatalf("workspace hello.txt changed: %q", got)
	}
	if got := readFile(t, filepath.Join(ws, "gone.txt")); got != "bye\n" {
		t.Fatalf("workspace gone.txt changed: %q", got)
	}

	if got := readFile(t, filepath.Join(sb.Upper, "new.txt")); got != "new\n" {
		t.Fatalf("staged new.txt = %q", got)
	}
	if got := readFile(t, filepath.Join(sb.Upper, "hello.txt")); got != "hi\nmore\n" {
		t.Fatalf("staged hello.txt = %q", got)
	}
	fi, err := os.Lstat(filepath.Join(sb.Upper, "gone.txt"))
	if err != nil || !isWhiteout(fi) {
		t.Fatalf("deleting gone.txt should leave a whiteout in B: %v %v", fi, err)
	}

	out, code := run(t, sb, "cat new.txt hello.txt; test ! -e gone.txt && echo gone")
	if code != 0 || !strings.Contains(out, "new\nhi\nmore\ngone") {
		t.Fatalf("the next command should see the staged changes: %d\n%s", code, out)
	}
}

// An edit that fails (old_string not found, say) leaves no copy of the file
// staged behind it; a file staged before the edit stays staged.
func TestFailedEditStagesNothing(t *testing.T) {
	sb, ws := newSandbox(t, map[string]string{"a.txt": "a\n"})
	mustRun(t, sb, "echo b > b.txt")
	failing := func(string, string) (string, error) { return "", errors.New("old_string not found") }

	for _, name := range []string{"a.txt", "b.txt"} {
		if _, err := sb.Stage(filepath.Join(ws, name), true, failing); err == nil {
			t.Fatalf("%s: the edit's error should come back", name)
		}
	}
	if _, err := os.Lstat(filepath.Join(sb.Upper, "a.txt")); !os.IsNotExist(err) {
		t.Fatalf("the failed edit left a copy of a.txt staged: %v", err)
	}
	if got := readFile(t, filepath.Join(sb.Upper, "b.txt")); got != "b\n" {
		t.Fatalf("b.txt was staged before the edit and should stay: %q", got)
	}
}

// Home is an empty tmpfs: writes vanish with the command and nothing of the
// real home (keys, config) is visible.
func TestSecureHomeIsNotMounted(t *testing.T) {
	sb, _ := newSandbox(t, nil)
	home := homeDir()
	marker := filepath.Join(home, ".optine-sandbox-test-"+filepath.Base(t.TempDir()))
	t.Cleanup(func() { os.Remove(marker) })

	out, code := run(t, sb, "echo pwned > "+marker+"; ls -A ~; cat ~/.ssh/id_ed25519 ~/.ssh/id_rsa 2>&1; ls ~/.config 2>&1")
	t.Logf("sandbox view of home:\n%s", out)
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("a write to home reached the real home: %v\n%s", err, out)
	}
	if strings.Contains(out, "PRIVATE KEY") {
		t.Fatalf("a key was readable in the sandbox:\n%s", out)
	}
	_ = code
}

func TestSecureHasNoDirectNetwork(t *testing.T) {
	sb, _ := newSandbox(t, nil)

	for _, cmd := range []string{
		"curl --noproxy '*' -sS -m 5 http://example.com",
		"curl --noproxy '*' -sS -m 5 http://1.1.1.1",
		"echo hi > /dev/tcp/1.1.1.1/80",
	} {
		out, code := run(t, sb, cmd)
		if code == 0 {
			t.Fatalf("%q reached the network directly:\n%s", cmd, out)
		}
		t.Logf("%s\n%s", cmd, out)
	}
}

// Every reason the sandbox cannot be built is an error; Enable then leaves
// Secure Mode off rather than running bash unsandboxed.
func TestCheckFailsClosed(t *testing.T) {
	withConfig(t)
	old := systemBwrap
	t.Cleanup(func() { systemBwrap = old })

	fake := func(script string) string {
		p := filepath.Join(t.TempDir(), "bwrap")
		if err := os.WriteFile(p, []byte("#!/bin/sh\n"+script), 0o755); err != nil {
			t.Fatal(err)
		}
		return p
	}

	for name, tc := range map[string]struct{ bwrap, want string }{
		"missing":      {filepath.Join(t.TempDir(), "nope"), "not installed"},
		"no overlay":   {fake(`case "$1" in --version) echo bubblewrap 0.4.0;; *) echo usage;; esac`), "cannot mount overlays"},
		"launch fails": {fake(`case "$1" in --version) echo bubblewrap 9.9;; --help) echo --overlay-src;; *) echo "no userns" >&2; exit 1;; esac`), "failed to start"},
	} {
		t.Run(name, func(t *testing.T) {
			systemBwrap = tc.bwrap
			t.Setenv("PATH", t.TempDir())

			if _, _, err := Check(); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Check() = %v, want an error mentioning %q", err, tc.want)
			}
			if sb, err := Enable("sess-x", t.TempDir()); err == nil || sb != nil || Active() != nil {
				t.Fatalf("Enable must fail closed, got %v %v", sb, err)
			}
		})
	}
}

// The classifier resolves paths through the sandbox view: a directory that
// exists only in B can be cd'd into, and a link staged in B is followed to
// its real target, so a sensitive target is still denied.
func TestClassifierSeesStagedChanges(t *testing.T) {
	sb, ws := newSandbox(t, nil)

	if out, code := run(t, sb, "mkdir newdir && ln -s "+filepath.Join(homeDir(), ".ssh")+" keys"); code != 0 {
		t.Fatalf("staging: %s", out)
	}

	if _, err := harnessPermissions.ClassifyCommand("cd newdir && ls", ws); err == nil {
		t.Fatal("on the host newdir does not exist, so the host classifier should refuse the cd")
	}
	actions, err := harnessPermissions.ClassifyCommandIn(sb.FS(), "cd newdir && ls", ws)
	if err != nil {
		t.Fatalf("the sandbox view has newdir: %v", err)
	}
	if got := actions[len(actions)-1].Dir; got != filepath.Join(ws, "newdir") {
		t.Fatalf("ls runs in %q, want newdir", got)
	}

	actions, err = harnessPermissions.ClassifyCommandIn(sb.FS(), "cat keys/id_ed25519", ws)
	if err != nil {
		t.Fatalf("classify: %v", err)
	}
	if d, why := harnessPermissions.BashPolicy(actions, ws, nil); d != harnessPermissions.Deny {
		t.Fatalf("a staged link into ~/.ssh must resolve to the sensitive path and be denied, got %v (%s) for %+v", d, why, actions)
	}
}

// serve starts a loopback HTTP server answering body.
func serve(t *testing.T, body string) (url, hostport string) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, body) }))
	t.Cleanup(srv.Close)
	return srv.URL, strings.TrimPrefix(srv.URL, "http://")
}

// Sandboxed bash reaches the network only through the proxy: an allowed host
// works, a denied one is refused, an unknown one is asked about (with the
// Secure Mode prompt), and the denylist beats the allowlist.
func TestSecureNetworkGoesThroughProxy(t *testing.T) {
	sb, ws := newSandbox(t, nil)
	harnessProxy.SetWorkspace(ws)

	allowedURL, allowed := serve(t, "allowed ok")
	deniedURL, denied := serve(t, "denied body")
	listedURL, listed := serve(t, "listed body")

	data, _ := json.Marshal(map[string]any{"workspace": ws, "allow": []string{listed}, "deny": []string{listed}})
	p := harnessProxy.ListPath(ws)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}

	var asked []string
	release := harnessProxy.Attend(func(hostport string, secure bool) harnessProxy.Answer {
		if !secure {
			t.Errorf("a sandbox request must use the Secure Mode prompt")
		}
		asked = append(asked, hostport)
		if hostport == allowed {
			return harnessProxy.Once
		}
		return harnessProxy.Deny
	})
	defer release()

	if out, code := run(t, sb, "curl -sSf "+allowedURL); code != 0 || !strings.Contains(out, "allowed ok") {
		t.Fatalf("allowed host through the proxy: %d\n%s", code, out)
	}
	if out, code := run(t, sb, "curl -sSf "+deniedURL); code == 0 || strings.Contains(out, "denied body") {
		t.Fatalf("denied host must be refused: %d\n%s", code, out)
	}
	if out, code := run(t, sb, "curl -sSf "+listedURL); code == 0 || strings.Contains(out, "listed body") {
		t.Fatalf("a host on both lists must be refused: %d\n%s", code, out)
	}
	if out, code := run(t, sb, "curl --noproxy '*' -sSf -m 5 "+allowedURL); code == 0 {
		t.Fatalf("bypassing the proxy must fail: %s", out)
	}

	if len(asked) != 2 || asked[0] != allowed || asked[1] != denied {
		t.Fatalf("prompts = %v, want the two unlisted hosts once each", asked)
	}
}
