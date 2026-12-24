package harnessTools

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/shtmthw/optine/internal/platform"
)

// MaxEditPreview caps each old/new excerpt in the result.
const MaxEditPreview = 2000

// editLockTimeout and editLockPoll bound the wait for another editor's lock.
const (
	editLockTimeout = 5 * time.Second
	editLockPoll    = 50 * time.Millisecond
)

// appendContent appends byte-for-byte, with no newline insertion.
func appendContent(fileData, additionString string) string {
	return fileData + additionString
}

// matchLineEndings gives an edit the line endings of the file it changes. The
// model writes \n even when read_file showed it \r\n, so without this an edit
// over several lines never matches such a file, and one that adds lines leaves
// it with mixed endings. Files that are mixed already are edited as asked.
func matchLineEndings(content, oldString, newString string) (string, string) {
	lines := strings.Count(content, "\n")
	if lines == 0 || strings.Count(content, "\r\n") != lines {
		return oldString, newString
	}

	crlf := func(s string) string {
		return strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\n", "\r\n")
	}
	if o, n := crlf(oldString), crlf(newString); o != n {
		return o, n
	}

	return oldString, newString
}

// writeAtomicReplace writes updated through a temp file, Sync, Chmod and Rename.
func writeAtomicReplace(dir, realPath, shownAs, updated string, mode os.FileMode) error {
	tmp, err := os.CreateTemp(dir, ".edit-*")
	if err != nil {
		return fmt.Errorf("edit_file %q: temp file: %w", shownAs, err)
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()

	if _, err := tmp.WriteString(updated); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("edit_file %q: writing temp: %w", shownAs, err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("edit_file %q: syncing temp: %w", shownAs, err)
	}
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("edit_file %q: chmod temp: %w", shownAs, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("edit_file %q: closing temp: %w", shownAs, err)
	}
	if err := platform.Rename(tmpName, realPath); err != nil {
		return fmt.Errorf("edit_file %q: replacing file: %w", shownAs, err)
	}
	return nil
}

// EditFile applies one exact oldString replacement, or appends newString when
// doAppend is true. The result is built only from what was actually read and
// written; the model's description is never used as fact.
func EditFile(realPath, oldString, newString string, doAppend bool) (string, error) {
	// Lock a sidecar file, not realPath: the atomic rename would leave a lock
	// on the old inode. All read-modify-write work runs under it.
	lockPath := filepath.Join(filepath.Dir(realPath), "."+filepath.Base(realPath)+".lock")

	return EditFileAs(realPath, realPath, lockPath, oldString, newString, doAppend)
}

// EditFileAs is EditFile changing realPath but naming it shownAs in the
// result and in errors, locking lockPath. Secure Mode edits the staged copy
// this way, with the lock outside the staging dir so it never shows up as a
// staged file.
func EditFileAs(realPath, shownAs, lockPath, oldString, newString string, doAppend bool) (string, error) {
	dir := filepath.Dir(realPath)

	lockedfile, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return "", fmt.Errorf("edit_file %q: lock file: %w", shownAs, err)
	}
	acquired := false
	deadline := time.Now().Add(editLockTimeout)
	var lockErr error
	for {
		lockErr = platform.TryLock(lockedfile)
		if lockErr == nil {
			acquired = true
			break
		}
		if time.Now().After(deadline) {
			break
		}
		time.Sleep(editLockPoll)
	}
	if !acquired {
		_ = lockedfile.Close()
		if lockErr != nil {
			return "", fmt.Errorf("edit_file %q: locked by another edit, re-read and retry: %v", shownAs, lockErr)
		}
		return "", fmt.Errorf("edit_file %q: locked by another edit, re-read and retry", shownAs)
	}
	defer func() {
		_ = platform.Unlock(lockedfile)
		_ = lockedfile.Close()
	}()

	data, err := os.ReadFile(realPath)
	if err != nil {
		return "", fmt.Errorf("edit_file %q: reading: %w", shownAs, err)
	}

	content := string(data)
	if platform.BackslashPaths { // Windows: git checks text files out with CRLF
		oldString, newString = matchLineEndings(content, oldString, newString)
	}

	info, err := os.Stat(realPath)
	if err != nil {
		return "", fmt.Errorf("edit_file %q: stat: %w", shownAs, err)
	}

	if doAppend {
		updated := appendContent(content, newString)
		newLines := countEditLines(newString)
		// Display-only start line: append starts on a fresh line after a
		// trailing newline, otherwise mid-line.
		startLine := countEditLines(content) + 1
		if content != "" && !strings.HasSuffix(content, "\n") {
			startLine = countEditLines(content)
		}
		if err := writeAtomicReplace(dir, realPath, shownAs, updated, info.Mode()); err != nil {
			return "", err
		}
		return FormatEditResult(shownAs, filepath.Dir(shownAs), filepath.Base(shownAs), startLine, startLine, newLines, len(data), len(updated), "", newString), nil
	}

	count := strings.Count(content, oldString)
	if count == 0 {
		return "", fmt.Errorf("edit_file %q: old_string not found, re-read the file and copy the exact text", shownAs)
	}
	if count > 1 {
		return "", fmt.Errorf("edit_file %q: old_string matches %d times, add more surrounding context so it matches exactly once", shownAs, count)
	}

	offset := strings.Index(content, oldString)
	startLine := strings.Count(content[:offset], "\n") + 1
	oldLines := countEditLines(oldString)
	newLines := countEditLines(newString)
	endLine := startLine + oldLines - 1

	updated := content[:offset] + newString + content[offset+len(oldString):]

	if err := writeAtomicReplace(dir, realPath, shownAs, updated, info.Mode()); err != nil {
		return "", err
	}

	return FormatEditResult(shownAs, filepath.Dir(shownAs), filepath.Base(shownAs), startLine, endLine, newLines, len(data), len(updated), oldString, newString), nil
}

// FormatEditResult builds the deterministic EDIT_OK reply.
func FormatEditResult(realPath, dir, file string, startLine, endLine, newLines, bytesBefore, bytesAfter int, oldString, newString string) string {
	oldPreview, oldTruncated := truncatePreview(oldString)
	newPreview, newTruncated := truncatePreview(newString)

	var b strings.Builder
	fmt.Fprintf(&b, "EDIT_OK path=%s dir=%s file=%s lines=%d-%d (new %d lines) bytes=%d->%d\n", realPath, dir, file, startLine, endLine, newLines, bytesBefore, bytesAfter)
	fmt.Fprintf(&b, "--- old (lines %d-%d):\n%s\n", startLine, endLine, oldPreview)
	if oldTruncated {
		fmt.Fprintf(&b, "[old truncated to %d chars]\n", MaxEditPreview)
	}
	fmt.Fprintf(&b, "+++ new (starts line %d, %d lines):\n%s\n", startLine, newLines, newPreview)
	if newTruncated {
		fmt.Fprintf(&b, "[new truncated to %d chars]\n", MaxEditPreview)
	}
	fmt.Fprintf(&b, "This has been changed from the old text above to the new text above in %s.", realPath)
	return b.String()
}

func truncatePreview(s string) (string, bool) {
	if len(s) > MaxEditPreview {
		return s[:MaxEditPreview], true
	}
	return s, false
}

// countEditLines counts displayed lines; a trailing newline does not add one.
func countEditLines(s string) int {
	if s == "" {
		return 0
	}
	n := strings.Count(s, "\n")
	if !strings.HasSuffix(s, "\n") {
		n++
	}
	return n
}
