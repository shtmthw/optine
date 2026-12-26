package platform

import (
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"unicode/utf16"

	"golang.org/x/sys/windows"
)

// Symlink makes path a link to target. Windows lets ordinary users create
// symlinks only in Developer Mode; without it a link to a directory becomes a
// junction, which programs follow the same way, and other links fail.
func Symlink(target, path string) error {
	err := os.Symlink(target, path)
	if !errors.Is(err, windows.ERROR_PRIVILEGE_NOT_HELD) {
		return err
	}

	abs := target
	if !filepath.IsAbs(abs) {
		abs = filepath.Join(filepath.Dir(path), abs)
	}
	if fi, statErr := os.Stat(abs); statErr != nil || !fi.IsDir() {
		return err
	}

	return Junction(filepath.Clean(abs), path)
}

// Junction makes path a directory junction to the absolute path target.
func Junction(target, path string) error {
	if err := os.Mkdir(path, 0o777); err != nil {
		return err
	}
	if err := setJunction(target, path); err != nil {
		_ = os.Remove(path)
		return &os.LinkError{Op: "junction", Old: target, New: path, Err: err}
	}

	return nil
}

func setJunction(target, path string) error {
	name, err := windows.UTF16PtrFromString(longPath(path))
	if err != nil {
		return err
	}
	h, err := windows.CreateFile(name, windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)

	// REPARSE_DATA_BUFFER for a mount point: the tag, the length of what
	// follows the header, then offset and length of two strings, each ending
	// in a zero that the lengths do not count.
	subst := utf16.Encode([]rune(`\??\` + target))
	print := utf16.Encode([]rune(target))
	substLen, printLen := 2*len(subst), 2*len(print)

	buf := binary.LittleEndian.AppendUint32(nil, windows.IO_REPARSE_TAG_MOUNT_POINT)
	for _, v := range []int{8 + substLen + 2 + printLen + 2, 0, 0, substLen, substLen + 2, printLen} {
		buf = binary.LittleEndian.AppendUint16(buf, uint16(v))
	}
	for _, s := range [][]uint16{subst, print} {
		for _, c := range append(s, 0) {
			buf = binary.LittleEndian.AppendUint16(buf, c)
		}
	}

	var n uint32
	return windows.DeviceIoControl(h, windows.FSCTL_SET_REPARSE_POINT, &buf[0], uint32(len(buf)), nil, 0, &n, nil)
}

// NotEmpty reports whether err is a directory's refusal to be removed while
// it holds entries.
func NotEmpty(err error) bool { return errors.Is(err, windows.ERROR_DIR_NOT_EMPTY) }

// Unavailable reports whether err means that a file cannot be opened or made
// for a reason only Windows has: another program holds it, or making a link
// takes a privilege.
func Unavailable(err error) bool {
	return errors.Is(err, windows.ERROR_SHARING_VIOLATION) || errors.Is(err, windows.ERROR_LOCK_VIOLATION) ||
		errors.Is(err, windows.ERROR_PRIVILEGE_NOT_HELD)
}

// OpenNoWait opens a file for reading without waiting for a writer when it
// turns out to be a fifo. Windows has no fifos among its files.
const OpenNoWait = os.O_RDONLY
