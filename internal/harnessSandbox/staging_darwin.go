package harnessSandbox

import (
	"io/fs"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

// B is written by optine itself here, never by the kernel, so its markers are
// optine's own: a deleted entry is an empty file with one attribute, a
// replaced directory carries another. The sandbox cannot forge them: B is out
// of its reach, and what it writes is staged without attributes.
const (
	whiteoutXattr = "com.shtmthw.optine.whiteout"
	opaqueXattr   = "com.shtmthw.optine.opaque"
)

func marked(path, attr string) bool {
	_, err := unix.Lgetxattr(path, attr, nil)
	return err == nil
}

// isWhiteout reports whether the entry of B that Lstat described as fi marks
// a deletion.
func isWhiteout(path string, fi fs.FileInfo) bool {
	return fi.Mode().IsRegular() && fi.Size() == 0 && marked(path, whiteoutXattr)
}

// isOpaque reports whether the directory dir hides the workspace's entries.
func isOpaque(dir string) bool { return marked(dir, opaqueXattr) }

// setOpaque marks dir as replacing the workspace's directory.
func setOpaque(dir string) error { return unix.Lsetxattr(dir, opaqueXattr, []byte("y"), 0) }

// makeWhiteout creates the deletion marker at path.
func makeWhiteout(path string) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}

	return unix.Lsetxattr(path, whiteoutXattr, []byte("y"), 0)
}

// changeStamp returns what changes in fi whenever the file does, however its
// times were set: the inode's change time and number.
func changeStamp(fi fs.FileInfo) (ctime int64, inode uint64) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, 0
	}

	return st.Ctimespec.Nano(), st.Ino
}
