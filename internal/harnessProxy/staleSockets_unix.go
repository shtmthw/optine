//go:build unix

package harnessProxy

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// removeStaleSocketDirs removes this user's socket dirs left by optine
// processes that have exited.
func removeStaleSocketDirs() {
	dirs, _ := filepath.Glob(filepath.Join(os.TempDir(), "optine-proxy-*-*"))
	for _, d := range dirs {
		rest := strings.TrimPrefix(filepath.Base(d), "optine-proxy-")
		pid, err := strconv.Atoi(rest[:max(strings.IndexByte(rest, '-'), 0)])
		if err != nil || pid == os.Getpid() {
			continue
		}
		fi, err := os.Lstat(d)
		if err != nil || !fi.IsDir() {
			continue
		}
		if st, ok := fi.Sys().(*syscall.Stat_t); !ok || int(st.Uid) != os.Getuid() {
			continue
		}
		if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
			_ = os.RemoveAll(d)
		}
	}
}
