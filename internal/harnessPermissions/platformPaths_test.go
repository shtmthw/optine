package harnessPermissions

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// decide is what bash would be told about cmd in the workspace root.
func decide(t *testing.T, cmd, root string) Decision {
	t.Helper()
	actions, err := ClassifyCommand(cmd, root)
	if err != nil {
		return Deny
	}
	d, _ := BashPolicy(actions, root, nil)
	return d
}

// quietTempDir is a resolved temp dir that no earlier test approved.
func quietTempDir(t *testing.T) string {
	t.Helper()
	return mustResolve(t, t.TempDir(), ".")
}

func runBash(t *testing.T, cmd, dir string) string {
	t.Helper()
	out, code := ExecBashContext(context.Background(), cmd, dir, time.Minute)
	if code != 0 {
		t.Fatalf("%s: exit %d: %s", cmd, code, out)
	}
	return strings.TrimSuffix(out, "\n[exit code 0]")
}

// bash runs the exact string that was classified, whatever is in it. Windows
// hands a program its arguments as one string, where quotes, backslashes and
// wildcards could be read differently.
func TestBashRunsExactlyWhatWasClassified(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "file.txt"), []byte("contents"), 0o600); err != nil {
		t.Fatal(err)
	}

	for cmd, want := range map[string]string{
		`printf '%s|' 'a\\b' "c\\\\d" e\\\\f`:   `a\\b|c\\d|e\\f|`,
		`printf '%s|' '\"' "\"" \"x\"`:          `\"|"|"x"|`,
		`printf '%s|' "it's" '"quoted"' 'a  b'`: `it's|"quoted"|a  b|`,
		`printf '%s|' '*.txt' "@file.txt" \*`:   `*.txt|@file.txt|*|`,
		`printf '%s|' *.txt`:                    `file.txt|`,
		"printf '%s|' 'héllo ✓' &&\nprintf end": "héllo ✓|end",
		`printf '%s|' 'trailing\'`:              `trailing\|`,
		`pwd>out&&cat<file.txt`:                 `contents`,
	} {
		if _, err := ClassifyCommand(cmd, dir); err != nil {
			t.Errorf("classify %s: %v", cmd, err)
		}
		if got := runBash(t, cmd, dir); got != want {
			t.Errorf("%s\nprinted %q\nwant    %q", cmd, got, want)
		}
	}
}

// The environment is scrubbed on every system, and ~ is the home dir the
// classifier expands it to.
func TestBashEnvironment(t *testing.T) {
	t.Setenv("OPTINE_TEST_API_KEY", "hunter2")
	t.Setenv("OPTINE_COMMAND", "hunter2")
	if out := runBash(t, "env", t.TempDir()); strings.Contains(out, "hunter2") {
		t.Fatalf("bash got a variable it must not:\n%s", out)
	}

	pwd := "pwd -P"
	if runtime.GOOS == "windows" {
		pwd = "pwd -W" // as C:/Users/me
	}
	got := strings.TrimSpace(runBash(t, "cd ~ && "+pwd, t.TempDir()))
	if want := mustResolve(t, homeDir, "."); !strings.EqualFold(filepath.FromSlash(got), want) {
		t.Fatalf("bash's ~ is %q, the classifier's is %q", got, want)
	}
}

// Discarding output needs no approval anywhere.
func TestDevNullIsNotAFile(t *testing.T) {
	root := quietTempDir(t)
	for _, cmd := range []string{"ls 2>/dev/null", "ls >/dev/null 2>&1", "cat a &>/dev/null"} {
		if d := decide(t, cmd, root); d != Allow {
			t.Errorf("%s: %v, want it allowed", cmd, d)
		}
	}
}

// macOS and Windows open .env when asked for .ENV.
func TestSensitiveNamesFollowTheFilesystem(t *testing.T) {
	root := quietTempDir(t)
	want := Deny
	if runtime.GOOS != "darwin" && runtime.GOOS != "windows" {
		want = Allow // another file
	}
	for _, cmd := range []string{"cat .ENV", "cat .Env.local", "cat .SSH/id_rsa", "diff --from-file=.ENV a", "cat */.ENV"} {
		if d := decide(t, cmd, root); d != want {
			t.Errorf("%s: %v, want %v", cmd, d, want)
		}
	}
	if d := decide(t, "cat .env", root); d != Deny {
		t.Errorf("cat .env: %v, want it denied", d)
	}
}

func TestProtectedStateIgnoresCaseLikeTheFilesystem(t *testing.T) {
	old := AuthPath
	AuthPath = filepath.Join(quietTempDir(t), "auth.json")
	t.Cleanup(func() { AuthPath = old })

	list := filepath.Join(filepath.Dir(AuthPath), "NETWORK", "x.json")
	if got, want := IsProtected(list), runtime.GOOS == "darwin" || runtime.GOOS == "windows"; got != want {
		t.Fatalf("IsProtected(%q) = %v, want %v", list, got, want)
	}
}

func words(texts ...string) []word {
	out := make([]word, len(texts))
	for i, s := range texts {
		out[i] = word{Text: s, GlobAt: -1}
	}
	return out
}

func texts(ws []word) []string {
	var out []string
	for _, w := range ws {
		out = append(out, w.Text)
	}
	return out
}

// macOS's find takes paths in places GNU find does not. Each must be seen.
func TestSplitBSDFind(t *testing.T) {
	for _, tc := range []struct{ args, starts, expr string }{
		{". -name x", ".", "-name x"},
		{"-x /etc -name x", "/etc", "-name x"},
		{"-EXdsx /etc /usr", "/etc /usr", ""},
		{"-f /etc -- /usr -type f", "/etc /usr", "-type f"},
		{"-f/etc", "/etc", ""},
		{"-xf /etc .", "/etc .", ""},
		{"-f -x /etc", "-x /etc", ""},
		{"-f", "", ""},
		{"-L . -delete", ".", "-delete"},
		{"-name x", "", "-name x"},
	} {
		starts, expr := splitBSDFind(words(strings.Fields(tc.args)...))
		if got := strings.Join(texts(starts), " "); got != tc.starts {
			t.Errorf("find %s: paths %q, want %q", tc.args, got, tc.starts)
		}
		if got := strings.Join(texts(expr), " "); got != tc.expr {
			t.Errorf("find %s: expression %q, want %q", tc.args, got, tc.expr)
		}
	}

	if runtime.GOOS == "darwin" {
		root := quietTempDir(t)
		for _, cmd := range []string{"find -x /etc", "find -f /etc", "find -f/etc -- .", "find -s ~/Documents -type f"} {
			if d := decide(t, cmd, root); d == Allow {
				t.Errorf("%s was allowed outside the workspace", cmd)
			}
		}
	}
}

// Only what is certainly a pattern is dropped, and only if it would be
// misread as a path.
func TestWithoutGrepPattern(t *testing.T) {
	for _, tc := range []struct{ args, want []string }{
		{[]string{`process\.env`, "src"}, []string{"src"}},
		{[]string{"-rn", `\bfoo\b`, "a", "b"}, []string{"-rn", "a", "b"}},
		{[]string{"-A3", "-B", "2", `\.go$`}, []string{"-A3", "-B", "2"}},
		{[]string{"--include=*.go", "// TODO", "."}, []string{"--include=*.go", "."}},
		{[]string{"-re", `\bfoo`, `dir\file`}, []string{"-re", `dir\file`}},
		{[]string{`dir\file`, "-e", "x"}, []string{"-e", "x", `dir\file`}}, // the operand is a file
		{[]string{"plain", "a"}, []string{"plain", "a"}},
		// Anything uncertain is kept.
		{[]string{"-f", `\patterns`, "a"}, []string{"-f", `\patterns`, "a"}},
		{[]string{`-e\x`, `\y`}, []string{`-e\x`, `\y`}},
		{[]string{"--file", `\p`, `\q`}, []string{"--file", `\p`, `\q`}},
		{[]string{"-e"}, []string{"-e"}},
	} {
		if got := texts(withoutGrepPattern(words(tc.args...))); !slices.Equal(got, tc.want) {
			t.Errorf("grep %q: %q, want %q", tc.args, got, tc.want)
		}
	}
}
