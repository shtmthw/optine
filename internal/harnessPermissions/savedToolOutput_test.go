package harnessPermissions

import (
	"bufio"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// savedOutputFixture makes a config dir holding one saved output file.
func savedOutputFixture(t *testing.T) (configDir, saved string) {
	t.Helper()

	configDir = t.TempDir()
	old := AuthPath
	AuthPath = filepath.Join(configDir, "auth.json")
	t.Cleanup(func() { AuthPath = old })

	dir := filepath.Join(configDir, SavedToolOutputDirName, "sess-1")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	saved = filepath.Join(dir, "m1-bash-1.txt")
	if err := os.WriteFile(saved, []byte("full output"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Policies compare resolved paths; a temp dir may sit behind a symlink.
	saved, err := filepath.EvalSymlinks(saved)
	if err != nil {
		t.Fatal(err)
	}

	return configDir, saved
}

// noPrompt is at EOF, so any approval prompt fails.
func noPrompt() *bufio.Reader { return bufio.NewReader(strings.NewReader("")) }

func TestSavedToolOutputRoot(t *testing.T) {
	configDir, _ := savedOutputFixture(t)

	if got, want := SavedToolOutputRoot(), filepath.Join(configDir, "savedToolOutput"); got != want {
		t.Fatalf("SavedToolOutputRoot() = %q, want %q", got, want)
	}

	AuthPath = ""
	if got := SavedToolOutputRoot(); got != "" || InsideSavedToolOutput("/anything") {
		t.Fatalf("with no config dir: root %q", got)
	}
}

func TestReadFilePolicyAllowsSavedToolOutput(t *testing.T) {
	_, saved := savedOutputFixture(t)

	got, err := ReadFilePolicy(map[string]any{"path": saved}, noPrompt())
	if err != nil || got != saved {
		t.Fatalf("ReadFilePolicy(saved output) = %q, %v; want it allowed without a prompt", got, err)
	}
}

// Other config folders, and links pointing out of the saved folder, still ask.
func TestReadFilePolicyStillAsksOutsideSavedToolOutput(t *testing.T) {
	configDir, saved := savedOutputFixture(t)

	beside := filepath.Join(configDir, "sessions", "s.json")
	if err := os.MkdirAll(filepath.Dir(beside), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(beside, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}

	outside := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(outside, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(filepath.Dir(saved), "link.txt")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}

	for name, path := range map[string]string{"another config folder": beside, "a link out of the saved folder": link} {
		if _, err := ReadFilePolicy(map[string]any{"path": path}, noPrompt()); err == nil {
			t.Fatalf("%s was read without asking", name)
		}
	}
}

func TestPolicyForActionSavedToolOutputIsReadOnly(t *testing.T) {
	_, saved := savedOutputFixture(t)
	root := t.TempDir()

	for _, tc := range []struct {
		name string
		a    Action
		want Decision
	}{
		{"grep a saved output", Action{Dir: root, Class: Read, Paths: []Access{{Path: saved, Mode: Read}}}, Allow},
		{"write to a saved output", Action{Dir: root, Class: Write, Paths: []Access{{Path: saved, Mode: Write}}}, Ask},
		{"read and write a saved output", Action{Dir: root, Class: Read | Write, Paths: []Access{{Path: saved, Mode: Read | Write}}}, Ask},
		{"delete a saved output", Action{Dir: root, Class: Delete, Paths: []Access{{Path: saved, Mode: Delete}}}, Ask},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, why := PolicyForAction(tc.a, root); got != tc.want {
				t.Fatalf("PolicyForAction = %v (%s), want %v", got, why, tc.want)
			}
		})
	}
}
