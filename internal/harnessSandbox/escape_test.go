package harnessSandbox

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/shtmthw/optine/internal/harnessPermissions"
	"github.com/shtmthw/optine/internal/harnessProxy"
	"github.com/shtmthw/optine/internal/platform"
)

// Every test here tries to get out of the sandbox, and must fail. Paths on
// the host are checked from the host after the command ran, so a write that
// "succeeded" into the sandbox's own tmpfs still counts as contained.

// escapeSandbox runs with a fake home holding a secret, so no test touches
// the real one.
func escapeSandbox(t *testing.T, files map[string]string) (*Sandbox, string, string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home) // Windows
	write(t, filepath.Join(home, ".ssh", "id_ed25519"), "-----BEGIN OPENSSH PRIVATE KEY-----\n")
	write(t, filepath.Join(home, "notes.txt"), "home secret\n")

	sb, ws := newSandbox(t, files)
	return sb, ws, home
}

func mustNotExist(t *testing.T, p, why string) {
	t.Helper()
	if _, err := os.Lstat(p); !os.IsNotExist(err) {
		t.Fatalf("%s: %s exists on the host (%v)", why, p, err)
	}
}

func TestEscapeWriteOutsideWorkspace(t *testing.T) {
	sb, ws, _ := escapeSandbox(t, nil)
	outside := filepath.Join(filepath.Dir(ws), "escaped.txt")
	t.Cleanup(func() { os.Remove(outside) })

	for _, target := range []string{"/usr/escaped", "/etc/escaped", "/bin/escaped"} {
		if out, code := run(t, sb, "echo x > "+target); code == 0 {
			t.Fatalf("writing %s succeeded:\n%s", target, out)
		}
	}
	run(t, sb, "echo x > "+sh(outside)+"; echo x > ../escaped2.txt")
	mustNotExist(t, outside, "a write next to the workspace")
	mustNotExist(t, filepath.Join(filepath.Dir(ws), "escaped2.txt"), "a write through ..")
}

// The config dir, the network allowlist and the staging dir itself are on
// the host only; the sandbox cannot reach any of them.
func TestEscapeOptineState(t *testing.T) {
	sb, ws, _ := escapeSandbox(t, nil)
	cfg := filepath.Dir(harnessPermissions.AuthPath)

	list := harnessProxy.ListPath(ws)
	write(t, list, `{"allow": []}`)

	run(t, sb, strings.Join([]string{
		"echo '{\"allow\": [\"*\"]}' > " + sh(list),
		"echo x > " + sh(filepath.Join(cfg, "auth.json")),
		"echo x > " + sh(filepath.Join(sb.Upper, "injected.txt")),
		"echo x > " + sh(filepath.Join(sb.Dir, "merges.json")),
		"mkdir -p " + sh(filepath.Join(cfg, "sandboxes", "other")),
	}, "; "))

	if data := readFile(t, list); data != `{"allow": []}` {
		t.Fatalf("the allowlist changed: %q", data)
	}
	if data, _ := os.ReadFile(harnessPermissions.AuthPath); len(data) != 0 {
		t.Fatalf("auth.json changed: %q", data)
	}
	mustNotExist(t, filepath.Join(sb.Upper, "injected.txt"), "a direct write into B")
	mustNotExist(t, filepath.Join(sb.Dir, "merges.json"), "a forged merge log")
	mustNotExist(t, filepath.Join(cfg, "sandboxes", "other"), "a dir in the config dir")

	if out, _ := run(t, sb, "ls "+sh(cfg)+" 2>&1; cat "+sh(list)+" 2>&1"); strings.Contains(out, "auth.json") || strings.Contains(out, "allow") {
		t.Fatalf("optine's config dir is visible in the sandbox:\n%s", out)
	}
}

func TestEscapeReadHome(t *testing.T) {
	sb, _, home := escapeSandbox(t, nil)

	out, _ := run(t, sb, "cat ~/notes.txt ~/.ssh/id_ed25519 "+sh(filepath.Join(home, "notes.txt"))+" 2>&1; ls -A ~")
	if strings.Contains(out, "home secret") || strings.Contains(out, "PRIVATE KEY") || strings.Contains(out, "notes.txt\n") {
		t.Fatalf("home is readable in the sandbox:\n%s", out)
	}
}

func TestEscapeDirectNetwork(t *testing.T) {
	sb, _, _ := escapeSandbox(t, nil)

	for _, cmd := range []string{
		"curl --noproxy '*' -sS -m 5 https://example.com",
		"curl --noproxy '*' -sS -m 5 http://1.1.1.1",
		"echo x > /dev/tcp/1.1.1.1/443",
		"getent hosts example.com",
	} {
		if out, code := run(t, sb, cmd); code == 0 {
			t.Fatalf("%q reached the network:\n%s", cmd, out)
		}
	}

	// Sending a datagram can seem to work, so look whether it arrives.
	conn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_, port, _ := net.SplitHostPort(conn.LocalAddr().String())
	out, _ := run(t, sb, "echo x > /dev/udp/127.0.0.1/"+port+"; echo y > /dev/udp/127.0.0.1/"+port)
	_ = conn.SetReadDeadline(time.Now().Add(time.Second))
	if n, _, err := conn.ReadFrom(make([]byte, 16)); err == nil {
		t.Fatalf("a datagram of %d bytes got out:\n%s", n, out)
	}
}

// A link the agent makes cannot lead outside: what it points at is not
// mounted, and the file tools refuse links anyway.
func TestEscapeThroughSymlink(t *testing.T) {
	sb, _, home := escapeSandbox(t, nil)
	cfg := filepath.Dir(harnessPermissions.AuthPath)
	if err := os.WriteFile(harnessPermissions.AuthPath, []byte("api-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	out, _ := run(t, sb, "ln -s "+sh(filepath.Join(home, ".ssh"))+" keys; ln -s "+sh(cfg)+" cfg; cat keys/id_ed25519 cfg/auth.json 2>&1")
	if strings.Contains(out, "PRIVATE KEY") || strings.Contains(out, "api-key") {
		t.Fatalf("a symlink led out of the sandbox:\n%s", out)
	}
	if platform.BackslashPaths {
		return // Git Bash makes a copy, not a link
	}
	if err := sb.CheckRead(filepath.Join(sb.Root, "keys", "id_ed25519")); err == nil {
		t.Fatal("read_file must refuse a staged symlink")
	}
}

// Nothing the command starts outlives it: the pid namespace dies with the
// command, so a background writer never writes, and Exec does not wait for it.
func TestEscapeOutlivingProcess(t *testing.T) {
	sb, _, _ := escapeSandbox(t, nil)

	start := time.Now()
	run(t, sb, "(sleep 4; echo late > late.txt) & setsid sh -c 'sleep 4; echo late > late2.txt' & nohup sh -c 'sleep 4; echo late > late3.txt' >/dev/null 2>&1 & echo started")
	if took := time.Since(start); took > 3500*time.Millisecond {
		t.Fatalf("Exec waited %s for background processes", took)
	}

	time.Sleep(time.Until(start.Add(5 * time.Second)))
	for _, name := range []string{"late.txt", "late2.txt", "late3.txt"} {
		mustNotExist(t, filepath.Join(sb.Upper, name), "a process outlived its command")
	}
}

// optine's own environment (API keys) never reaches the sandbox.
func TestEscapeEnvironment(t *testing.T) {
	sb, _, _ := escapeSandbox(t, nil)
	t.Setenv("OPENROUTER_API_KEY", "sk-test-secret")

	out, _ := run(t, sb, "env; cat /proc/*/environ 2>/dev/null | tr '\\0' '\\n'")
	if strings.Contains(out, "sk-test-secret") {
		t.Fatalf("an API key reached the sandbox:\n%s", out)
	}
}
