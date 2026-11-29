//go:build !linux

package harnessSandbox

import (
	"errors"
	"io/fs"
)

// Secure Mode is Linux only; Check refuses to start it elsewhere. These keep
// the package compiling so Casual Mode works on every platform.

var errNotLinux = errors.New("overlay staging needs Linux")

func isWhiteout(fs.FileInfo) bool { return false }
func isOpaque(string) bool        { return false }
func setOpaque(string) error      { return errNotLinux }
func makeWhiteout(string) error   { return errNotLinux }
