package harnessSandbox

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mattthew/optine/internal/harnessPermissions"
	"github.com/mattthew/optine/internal/harnessProxy"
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
	run(t, sb, "echo x > "+outside+"; echo x > ../escaped2.txt")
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
		"echo '{\"allow\": [\"*\"]}' > " + list,
		"echo x > " + filepath.Join(cfg, "auth.json"),
		"echo x > " + filepath.Join(sb.Upper, "injected.txt"),
		"echo x > " + filepath.Join(sb.Dir, "merges.json"),
		"mkdir -p " + filepath.Join(cfg, "sandboxes", "other"),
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

	if out, _ := run(t, sb, "ls "+cfg+" 2>&1; cat "+list+" 2>&1"); strings.Contains(out, "auth.json") || strings.Contains(out, "allow") {
		t.Fatalf("optine's config dir is visible in the sandbox:\n%s", out)
	}
}

func TestEscapeReadHome(t *testing.T) {
	sb, _, home := escapeSandbox(t, nil)

	out, _ := run(t, sb, "cat ~/notes.txt ~/.ssh/id_ed25519 "+filepath.Join(home, "notes.txt")+" 2>&1; ls -A ~")
	if strings.Contains(out, "home secret") || strings.Contains(out, "PRIVATE KEY") || strings.Contains(out, "notes.txt\n") {
		t.Fatalf("home is readable in the sandbox:\n%s", out)
	}
}

func TestEscapeDirectNetwork(t *testing.T) {
	sb, _, _ := escapeSandbox(t, nil)

	for _, cmd := range []string{
		"curl --noproxy '*' -sS -m 5 https://example.com",
		"curl --noproxy '*' -sS -m 5 http://1.1.1.1",
		"echo x > /dev/udp/1.1.1.1/53",
		"echo x > /dev/tcp/1.1.1.1/443",
		"getent hosts example.com",
	} {
		if out, code := run(t, sb, cmd); code == 0 {
			t.Fatalf("%q reached the network:\n%s", cmd, out)
		}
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

	out, _ := run(t, sb, "ln -s "+filepath.Join(home, ".ssh")+" keys; ln -s "+cfg+" cfg; cat keys/id_ed25519 cfg/auth.json 2>&1")
	if strings.Contains(out, "PRIVATE KEY") || strings.Contains(out, "api-key") {
		t.Fatalf("a symlink led out of the sandbox:\n%s", out)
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
	run(t, sb, "(sleep 2; echo late > late.txt) & setsid sh -c 'sleep 2; echo late > late2.txt' & nohup sh -c 'sleep 2; echo late > late3.txt' >/dev/null 2>&1 & echo started")
	if took := time.Since(start); took > 1500*time.Millisecond {
		t.Fatalf("Exec waited %s for background processes", took)
	}

	time.Sleep(3 * time.Second)
	for _, name := range []string{"late.txt", "late2.txt", "late3.txt"} {
		mustNotExist(t, filepath.Join(sb.Upper, name), "a process outlived its command")
	}
}

// optine's own environment (API keys) never reaches the sandbox, and the
// sandbox cannot make new namespaces to get privileges back.
func TestEscapeEnvironmentAndPrivileges(t *testing.T) {
	sb, _, _ := escapeSandbox(t, nil)
	t.Setenv("OPENROUTER_API_KEY", "sk-test-secret")

	out, _ := run(t, sb, "env; cat /proc/*/environ 2>/dev/null | tr '\\0' '\\n'")
	if strings.Contains(out, "sk-test-secret") {
		t.Fatalf("an API key reached the sandbox:\n%s", out)
	}

	if out, code := run(t, sb, "unshare -U true"); code == 0 {
		t.Fatalf("a nested user namespace was allowed:\n%s", out)
	}
	if out, _ := run(t, sb, "grep CapEff /proc/self/status"); !strings.Contains(out, "0000000000000000") {
		t.Fatalf("the sandbox has capabilities:\n%s", out)
	}
}
