package harnessSandbox

import (
	"io/fs"
	"os"
)

// B is written by optine itself here, never by the kernel, so its markers are
// optine's own, kept in NTFS alternate data streams: a deleted entry is an
// empty file with one stream, a replaced directory has another. The sandbox
// cannot forge them: B is out of its reach, and what it writes is staged
// without streams.
const (
	whiteoutStream = ":optine.whiteout"
	opaqueStream   = ":optine.opaque"
)

func marked(path, stream string) bool {
	f, err := os.Open(path + stream)
	if err != nil {
		return false
	}
	_ = f.Close()

	return true
}

// isWhiteout reports whether the entry of B that Lstat described as fi marks
// a deletion.
func isWhiteout(path string, fi fs.FileInfo) bool {
	return fi.Mode().IsRegular() && fi.Size() == 0 && marked(path, whiteoutStream)
}

// isOpaque reports whether the directory dir hides the workspace's entries.
func isOpaque(dir string) bool { return marked(dir, opaqueStream) }

// setOpaque marks dir as replacing the workspace's directory.
func setOpaque(dir string) error { return os.WriteFile(dir+opaqueStream, []byte("y"), 0o600) }

// makeWhiteout creates the deletion marker at path.
func makeWhiteout(path string) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}

	return os.WriteFile(path+whiteoutStream, []byte("y"), 0o600)
}

// changeStamp has nothing to add on Windows: a directory listing holds only
// size and times, and opening every file of the workspace for more would make
// each command wait.
func changeStamp(fs.FileInfo) (ctime int64, inode uint64) { return 0, 0 }
