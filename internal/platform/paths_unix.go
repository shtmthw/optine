//go:build unix

package platform

import (
	"io/fs"
	"path/filepath"
	"syscall"
)

// BackslashPaths is whether a backslash separates path elements.
const BackslashPaths = false

// BashPath maps a path as typed in bash, in the host directory dir, to the
// host path bash opens for it. Here they are the same thing.
func BashPath(_, p string) (string, error) { return p, nil }

// ToolPath checks and maps a path the model gave to a file tool.
func ToolPath(p string) (string, error) { return p, nil }

// EvalSymlinks returns path with every link in it resolved.
func EvalSymlinks(path string) (string, error) { return filepath.EvalSymlinks(path) }

// IsDevice reports whether path names a device in every directory.
func IsDevice(string) bool { return false }

// IsLink reports whether path, which Lstat described as fi, leads elsewhere.
func IsLink(_ string, fi fs.FileInfo) bool { return fi.Mode()&fs.ModeSymlink != 0 }

// LinkCount returns how many names the file at path has. fi is from Lstat.
func LinkCount(_ string, fi fs.FileInfo) (uint64, bool) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}

	return uint64(st.Nlink), true
}
