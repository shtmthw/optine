//go:build !linux && !darwin && !windows

package harnessSandbox

import (
	"errors"
	"io/fs"
)

// Secure Mode does not start here, so B never holds anything.
var errUnsupported = errors.New("secure mode is unavailable on this system")

func isWhiteout(string, fs.FileInfo) bool                 { return false }
func isOpaque(string) bool                                { return false }
func setOpaque(string) error                              { return errUnsupported }
func makeWhiteout(string) error                           { return errUnsupported }
func changeStamp(fs.FileInfo) (ctime int64, inode uint64) { return 0, 0 }
