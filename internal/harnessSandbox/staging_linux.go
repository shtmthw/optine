package harnessSandbox

import (
	"io/fs"
	"syscall"
)

// An unprivileged overlay (bwrap mounts it with userxattr) marks a deleted
// entry with a 0:0 character device and a replaced directory with
// user.overlay.opaque=y. trusted.* is not used: an unprivileged user can
// neither set nor read it.
const opaqueXattr = "user.overlay.opaque"

// isWhiteout reports whether the entry of B that Lstat described as fi is an
// overlay whiteout.
func isWhiteout(_ string, fi fs.FileInfo) bool {
	if fi.Mode()&fs.ModeCharDevice == 0 {
		return false
	}
	st, ok := fi.Sys().(*syscall.Stat_t)

	return ok && st.Rdev == 0
}

// isOpaque reports whether the directory dir hides the lower layer's entries.
func isOpaque(dir string) bool {
	buf := make([]byte, 8)
	n, err := syscall.Getxattr(dir, opaqueXattr, buf)

	return err == nil && n == 1 && buf[0] == 'y'
}

// setOpaque marks dir as replacing the lower layer's directory.
func setOpaque(dir string) error {
	return syscall.Setxattr(dir, opaqueXattr, []byte("y"), 0)
}

// makeWhiteout creates the overlay's deletion marker at path. Linux 5.8+
// lets an unprivileged user create exactly this device.
func makeWhiteout(path string) error {
	return syscall.Mknod(path, syscall.S_IFCHR, 0) // mode 0, device 0:0
}

// changeStamp returns what changes in fi whenever the file does, however its
// times were set: the inode's change time and number.
func changeStamp(fi fs.FileInfo) (ctime int64, inode uint64) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, 0
	}

	return st.Ctim.Nano(), st.Ino
}
