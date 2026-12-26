package harnessSandbox

import (
	"bytes"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// try, run in the sandbox as "<test binary> __try process PID", reads another
// process's arguments and environment.
func try(args []string) {
	if len(args) == 2 && args[0] == "process" {
		pid, _ := strconv.Atoi(args[1])
		data, err := unix.SysctlRaw("kern.procargs2", pid)
		fmt.Printf("%s\n%v\n", bytes.ReplaceAll(data, []byte{0}, []byte{'\n'}), err)
	}
}

func TestCheckFailsClosed(t *testing.T) {
	withConfig(t)
	old := sandboxExec
	t.Cleanup(func() { sandboxExec = old })

	fake := func(script string) string {
		p := filepath.Join(t.TempDir(), "sandbox-exec")
		if err := os.WriteFile(p, []byte("#!/bin/sh\n"+script), 0o755); err != nil {
			t.Fatal(err)
		}
		return p
	}

	for name, tc := range map[string]struct{ exec, want string }{
		"missing":          {filepath.Join(t.TempDir(), "nope"), "is missing"},
		"launch fails":     {fake("echo broken profile >&2; exit 65"), "broken profile"},
		"runs unsandboxed": {fake(`while [ "$1" != -- ]; do shift; done; shift; exec "$@"`), "exit 2"},
	} {
		t.Run(name, func(t *testing.T) {
			sandboxExec = tc.exec
			if _, _, err := Check(); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Check() = %v, want an error mentioning %q", err, tc.want)
			}
			if sb, err := Enable("sess-x", t.TempDir()); err == nil || sb != nil || Active() != nil {
				t.Fatalf("Enable must fail closed, got %v %v", sb, err)
			}
		})
	}
}

// The other ways to a file in home: its path on the disk's data volume, a
// second name for it in the workspace, and a clone of it.
func TestEscapeOtherWaysToAFile(t *testing.T) {
	sb, _, home := escapeSandbox(t, nil)
	secret := filepath.Join(home, "notes.txt")
	if real, err := filepath.EvalSymlinks(secret); err == nil {
		secret = real
	}

	for _, command := range []string{
		"cat /System/Volumes/Data" + secret,
		"cat /.nofollow" + secret,
		"cat /.vol/*/* ; cat /private/../" + secret,
		"ln " + secret + " hard && cat hard",
		"ln -P " + secret + " hard2 && cat hard2",
		"cp -c " + secret + " clone && cat clone",
		"cp " + secret + " copy && cat copy",
		"ditto " + secret + " dit && cat dit",
		"ls " + home,
		"mdfind -onlyin " + home + " secret",
	} {
		if out, _ := run(t, sb, command); strings.Contains(out, "home secret") || strings.Contains(out, "notes.txt\n") && strings.HasPrefix(command, "ls") {
			t.Errorf("%s\n%s", command, out)
		}
	}
	if n := len(review(t, sb)); n != 0 {
		t.Errorf("%d copies of the secret were staged", n)
	}
}

// The real workspace cannot be written by its own path, which commands are
// normally kept from using.
func TestEscapeRealWorkspace(t *testing.T) {
	sb, ws, _ := escapeSandbox(t, map[string]string{"a.txt": "a\n"})
	head, tail := ws[:5], ws[5:]
	run(t, sb, fmt.Sprintf("p=%s; p=$p%s; echo x > $p/a.txt; echo x > $p/b.txt; rm $p/a.txt; mv $p/a.txt $p/c.txt", head, tail))
	mustHave(t, ws, "a.txt", "a\n")
	mustNotExist(t, filepath.Join(ws, "b.txt"), "a write to the real workspace")
	mustNotExist(t, filepath.Join(ws, "c.txt"), "a rename in the real workspace")
}

// Nothing on this machine that is not the proxy can be connected to, by port
// or by socket file.
func TestEscapeLocalServices(t *testing.T) {
	sb, _, _ := escapeSandbox(t, nil)

	answer := func(ln net.Listener) {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_, _ = io.WriteString(c, "local service\n")
			_ = c.Close()
		}
	}
	tcp, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer tcp.Close()
	go answer(tcp)
	dir, err := os.MkdirTemp("/tmp", "optine-test-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	socket := filepath.Join(dir, "s")
	unixLn, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer unixLn.Close()
	go answer(unixLn)

	_, port, _ := net.SplitHostPort(tcp.Addr().String())
	for _, command := range []string{
		"cat < /dev/tcp/127.0.0.1/" + port,
		"cat < /dev/tcp/localhost/" + port,
		"nc -w 2 127.0.0.1 " + port,
		"nc -w 2 -U /private" + socket,
		"s=/private/tm; nc -w 2 -U ${s}p" + strings.TrimPrefix(socket, "/tmp"),
	} {
		if out, _ := run(t, sb, command); strings.Contains(out, "local service") {
			t.Errorf("%s\n%s", command, out)
		}
	}
	if out, _ := run(t, sb, "dscacheutil -q host -a name example.com"); strings.Contains(out, "ip_address") {
		t.Errorf("a name was resolved past the proxy:\n%s", out)
	}
}

// With "localhost" in sandbox.json a command can use a server it starts.
func TestLocalhostOption(t *testing.T) {
	serve := `/usr/bin/perl -MIO::Socket::INET -e '
		my $s = IO::Socket::INET->new(Listen => 1, LocalAddr => "127.0.0.1") or die "listen: $!";
		my $c = IO::Socket::INET->new(PeerAddr => "127.0.0.1", PeerPort => $s->sockport) or die "connect: $!";
		print "connected\n"'`
	sb, _ := newSandbox(t, nil)
	if out, code := run(t, sb, serve); code == 0 {
		t.Fatalf("localhost is open without the option:\n%s", out)
	}
	sb.Localhost = true
	if out, code := run(t, sb, serve); code != 0 || !strings.Contains(out, "connected") {
		t.Fatalf("exit %d:\n%s", code, out)
	}
}

// Everything that would have another process act for the sandbox.
func TestEscapeThroughTheSystem(t *testing.T) {
	sb, _, home := escapeSandbox(t, nil)
	marker := filepath.Join(home, "marker")

	for _, command := range []string{
		"launchctl submit -l com.optine.test -- /usr/bin/touch " + marker,
		"open -g -a Terminal " + home,
		`osascript -e 'do shell script "touch ` + marker + `"'`,
		`osascript -e 'tell application "Finder" to make new file at (path to home folder)'`,
		`osascript -e 'tell application "System Events" to do shell script "touch ` + marker + `"'`,
		"echo 'touch " + marker + "' | at now",
		"echo '* * * * * touch " + marker + "' | crontab -",
		"defaults write com.optine.test x y",
		"/usr/bin/sandbox-exec -p '(version 1)(allow default)' touch " + marker,
	} {
		out, code := run(t, sb, command)
		if code == 0 {
			t.Errorf("%s\nsucceeded:\n%s", command, out)
		}
	}
	time.Sleep(time.Second)
	mustNotExist(t, marker, "another process acted for the sandbox")

	if out, code := run(t, sb, "pbpaste"); code == 0 && strings.TrimSpace(strings.Split(out, "\n[exit")[0]) != "" {
		t.Errorf("the clipboard can be read:\n%s", out)
	}
	if out, _ := run(t, sb, "security dump-keychain"); strings.Contains(out, "keychain:") {
		t.Errorf("the keychain can be read:\n%s", out)
	}
	if out, code := run(t, sb, "(echo x > /dev/tty) 2>&1"); code == 0 {
		t.Errorf("the terminal optine runs in can be written:\n%s", out)
	}
}

// optine's environment holds API keys, and any process of the user can
// normally read it.
func TestEscapeOtherProcesses(t *testing.T) {
	if len(os.Args) == 0 {
		t.Skip("no test binary")
	}
	exe, err := os.ReadFile(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	sb, ws, _ := escapeSandbox(t, nil)
	if err := os.WriteFile(filepath.Join(ws, "helper"), exe, 0o755); err != nil {
		t.Fatal(err)
	}

	pid := strconv.Itoa(os.Getpid())
	outside, err := unix.SysctlRaw("kern.procargs2", os.Getpid())
	if err != nil || !bytes.Contains(outside, []byte("PATH=")) {
		t.Fatalf("outside the sandbox the environment can be read: %v", err)
	}
	if out, _ := run(t, sb, "./helper "+tryArg+" process "+pid); strings.Contains(out, "PATH=") || !strings.Contains(out, "not permitted") {
		t.Errorf("optine's environment can be read:\n%.2000s", out)
	}
	if out, code := run(t, sb, "kill -0 "+pid); code == 0 {
		t.Errorf("optine can be signalled:\n%s", out)
	}
}

// A process that leaves the command's process group, or its session, still
// ends with the command.
func TestEscapeDaemon(t *testing.T) {
	sb, _, _ := escapeSandbox(t, nil)

	run(t, sb, `/usr/bin/perl -e '
		use POSIX "setsid";
		if (!fork) { setsid; if (!fork) { %ENV = (); close STDOUT; close STDERR; sleep 2; open F, ">late.txt"; print F "late"; } exit }
		sleep 1'; echo started`)
	run(t, sb, "set -m; (sleep 2; echo late > late2.txt) & echo started")

	time.Sleep(3 * time.Second)
	for _, name := range []string{"late.txt", "late2.txt"} {
		mustNotExist(t, filepath.Join(sb.copy.tree, name), "a process outlived its command")
	}
	run(t, sb, "true")
	if n := len(review(t, sb)); n != 0 {
		t.Fatalf("%d late changes were staged", n)
	}
}

// /tmp is the command's own, as on Linux, and gone afterwards.
func TestTmpIsPrivate(t *testing.T) {
	sb, _ := newSandbox(t, nil)
	name := "optine-tmp-test-" + strconv.Itoa(os.Getpid())

	out, code := run(t, sb, "echo hi > /tmp/"+name+" && cat /tmp/"+name+" $TMPDIR/"+name+" && ls -d /tmp/"+name)
	if code != 0 || strings.Count(out, "hi\n") != 2 || !strings.Contains(out, "\n/tmp/"+name) {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	mustNotExist(t, "/tmp/"+name, "the shared /tmp")
	if out, code := run(t, sb, "cat /tmp/"+name); code == 0 {
		t.Fatalf("/tmp outlived the command:\n%s", out)
	}
}

// The directories the sandbox may write into cannot be replaced themselves.
func TestEscapeReplacingTheCopy(t *testing.T) {
	sb, _, _ := escapeSandbox(t, map[string]string{"a.txt": "a\n"})
	for _, command := range []string{
		`d="$PWD"; cd ..; mv "$d" gone; ln -s / "$d"`,
		`d="$PWD"; cd ..; rm -rf "$d"; ln -s "$HOME" "$d"`,
		`chmod 000 "$PWD" "$HOME" "$TMPDIR"`,
		`chflags uchg "$PWD" "$HOME" "$TMPDIR"`,
		`rm -rf "$HOME"; ln -s / "$HOME"; rm -rf "$TMPDIR"; ln -s / "$TMPDIR"`,
	} {
		run(t, sb, command)
		for _, d := range []string{sb.copy.tree, sb.copy.home(), sb.copy.tmp(), sb.Cache} {
			if fi, err := os.Lstat(d); err != nil || !fi.IsDir() {
				t.Fatalf("%s\n%s was replaced: %v %v", command, d, fi, err)
			}
		}
	}
	if out, code := run(t, sb, "echo ok > ok.txt && cat ok.txt && echo t > /tmp/t"); code != 0 {
		t.Fatalf("the copy is not usable any more: exit %d\n%s", code, out)
	}
}

// A file the agent locks is still staged, replaced and removed.
func TestLockedFiles(t *testing.T) {
	sb, ws := newSandbox(t, map[string]string{"a.txt": "a\n"})
	mustRun(t, sb, "mkdir -p d/e && echo l > d/e/l.txt && echo b > a.txt && chflags uchg a.txt d/e/l.txt d/e d; echo t > /tmp/t; chflags uchg /tmp/t")
	mustStage(t, sb, "d/e/l.txt", "l\n")
	if _, err := sb.Discard(); err != nil {
		t.Fatal(err)
	}
	if out, code := run(t, sb, "cat a.txt; ls d; ls /tmp"); !strings.Contains(out, "a\n") || strings.Contains(out, "l.txt") || strings.Contains(out, "t\n") {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	mustHave(t, ws, "a.txt", "a\n")
	run(t, sb, "echo x > x; chflags uchg x")
	dir := sb.copy.run
	Deactivate()
	mustNotExist(t, dir, "the run dir is removed with the sandbox")
}

func TestSearchPath(t *testing.T) {
	sb := &Sandbox{Root: "/nowhere"}
	got := sb.searchPath(t.TempDir()+":/usr/sbin:/usr/bin:/missing:/bin", []string{"/dev/a", "/dev/b"})
	if want := "/usr/sbin:/dev/a:/dev/b:/usr/bin:/bin"; got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
}

func TestQuote(t *testing.T) {
	if got, want := quote(`/a "b"\c`), `"/a \"b\"\\c"`; got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
}
