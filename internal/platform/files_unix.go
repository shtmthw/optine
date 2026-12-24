//go:build unix

package platform

import (
	"os"
	"syscall"
)

// TryLock takes an exclusive lock on f, or fails at once when another
// process or handle holds it. Closing f releases it.
func TryLock(f *os.File) error { return syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) }

// Unlock releases TryLock's lock.
func Unlock(f *os.File) error { return syscall.Flock(int(f.Fd()), syscall.LOCK_UN) }

// Rename moves from to to, replacing it.
func Rename(from, to string) error { return os.Rename(from, to) }
