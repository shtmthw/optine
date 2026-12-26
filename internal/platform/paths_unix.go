//go:build unix

package platform

import (
	"errors"
	"io/fs"
	"os"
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

// Symlink makes path a link to target.
func Symlink(target, path string) error { return os.Symlink(target, path) }

// NotEmpty reports whether err is a directory's refusal to be removed while
// it holds entries.
func NotEmpty(err error) bool {
	return errors.Is(err, syscall.ENOTEMPTY) || errors.Is(err, syscall.EEXIST)
}

// Unavailable reports whether err means that a file cannot be opened or made
// for a reason only Windows has.
func Unavailable(error) bool { return false }

// OpenNoWait opens a file for reading without waiting for a writer when it
// turns out to be a fifo.
const OpenNoWait = os.O_RDONLY | syscall.O_NONBLOCK
