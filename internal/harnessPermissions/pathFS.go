package harnessPermissions

import (
	"io/fs"
	"os"

	"github.com/shtmthw/optine/internal/platform"
)

// FS is the filesystem the classifier and the file-tool policies check paths
// against. Casual Mode uses the host. Secure Mode uses the workspace as
// sandboxed bash sees it: the agent's staged changes layered over the real
// workspace, so a directory the agent created in the sandbox exists for the
// policy too.
type FS interface {
	Lstat(name string) (fs.FileInfo, error)
	EvalSymlinks(path string) (string, error)
}

// HostFS is the real filesystem.
var HostFS FS = hostFS{}

type hostFS struct{}

func (hostFS) Lstat(name string) (fs.FileInfo, error) {
	if platform.IsDevice(name) { // Windows finds NUL in every directory
		return nil, &fs.PathError{Op: "lstat", Path: name, Err: fs.ErrNotExist}
	}

	return os.Lstat(name)
}

func (hostFS) EvalSymlinks(path string) (string, error) { return platform.EvalSymlinks(path) }

// statIn follows symlinks the way os.Stat does, through fsys.
func statIn(fsys FS, path string) (fs.FileInfo, error) {
	resolved, err := fsys.EvalSymlinks(path)
	if err != nil {
		return nil, err
	}

	return fsys.Lstat(resolved)
}
