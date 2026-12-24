package harnessTools

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestMatchLineEndings(t *testing.T) {
	for name, tc := range map[string]struct{ content, old, new, wantOld, wantNew string }{
		"crlf file":            {"a\r\nb\r\n", "a\nb", "x\ny\nz", "a\r\nb", "x\r\ny\r\nz"},
		"already crlf":         {"a\r\nb\r\n", "a\r\nb", "x\r\ny", "a\r\nb", "x\r\ny"},
		"lf file":              {"a\nb\n", "a\nb", "x\ny", "a\nb", "x\ny"},
		"mixed file":           {"a\r\nb\nc", "a\r\nb", "x\ny", "a\r\nb", "x\ny"},
		"no line break":        {"ab", "a", "x\ny", "a", "x\ny"},
		"converting the file":  {"a\r\nb\r\n", "a\r\n", "a\n", "a\r\n", "a\n"},
		"append to a crlf one": {"a\r\n", "", "b\n", "", "b\r\n"},
	} {
		if o, n := matchLineEndings(tc.content, tc.old, tc.new); o != tc.wantOld || n != tc.wantNew {
			t.Errorf("%s: got %q -> %q, want %q -> %q", name, o, n, tc.wantOld, tc.wantNew)
		}
	}
}

// On Windows an edit over several lines works on the CRLF files git checks
// out, and leaves no mixed endings. Elsewhere an edit stays byte-exact.
func TestEditFileOnACRLFFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.txt")
	if err := os.WriteFile(path, []byte("one\r\ntwo\r\nthree\r\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	_, err := EditFile(path, "one\ntwo", "1\n2\n2b", false)
	want := "1\r\n2\r\n2b\r\nthree\r\n"
	if runtime.GOOS != "windows" {
		if err == nil {
			t.Fatal("old_string is not in the file byte for byte, the edit must fail")
		}
		want = "one\r\ntwo\r\nthree\r\n"
	} else if err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(path); string(got) != want {
		t.Fatalf("file = %q, want %q", got, want)
	}
}
