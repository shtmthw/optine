package harnessSandbox

import (
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"

	"github.com/shtmthw/optine/internal/platform"
)

// unlockIn takes the flags off rel that keep even its owner from removing it
// (chflags uchg).
func unlockIn(root *os.Root, rel string) {
	if f, err := root.OpenFile(rel, platform.OpenNoWait, 0); err == nil {
		_ = unix.Fchflags(int(f.Fd()), 0)
		_ = f.Close()
	}
}

// cloneIn makes rel in root a clone of the file host: APFS shares the bytes
// until one of the two changes, so a big workspace is copied in moments and
// takes no space. It reports false when the volume cannot, or the two are on
// different volumes.
func cloneIn(root *os.Root, host, rel string) bool {
	src, err := os.Open(host)
	if err != nil {
		return false
	}
	defer src.Close()
	dir, err := root.Open(filepath.Dir(rel))
	if err != nil {
		return false
	}
	defer dir.Close()

	return unix.Fclonefileat(int(src.Fd()), int(dir.Fd()), filepath.Base(rel), 0) == nil
}
