package platform

import (
	"errors"
	"os"
	"time"

	"golang.org/x/sys/windows"
)

// TryLock takes an exclusive lock on f, or fails at once when another
// process or handle holds it. Closing f releases it.
func TryLock(f *os.File) error {
	return windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, new(windows.Overlapped))
}

// Unlock releases TryLock's lock.
func Unlock(f *os.File) error {
	return windows.UnlockFileEx(windows.Handle(f.Fd()), 0, 1, 0, new(windows.Overlapped))
}

// renameTimeout bounds how long Rename waits for another program to let go.
const renameTimeout = 2 * time.Second

// Rename moves from to to, replacing it. Windows refuses while another
// program has either file open, which virus scanners and indexers do for a
// moment after every write, so it tries again for a short while.
func Rename(from, to string) error {
	deadline := time.Now().Add(renameTimeout)
	for wait := time.Millisecond; ; wait *= 2 {
		err := os.Rename(from, to)
		busy := errors.Is(err, windows.ERROR_ACCESS_DENIED) || errors.Is(err, windows.ERROR_SHARING_VIOLATION)
		if !busy || time.Now().Add(wait).After(deadline) {
			return err
		}
		time.Sleep(wait)
	}
}
