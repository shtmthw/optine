package harnessTools

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/shtmthw/optine/internal/harnessPermissions"
	"github.com/shtmthw/optine/internal/platform"
)

// MaxWritePreview caps the content excerpt in the result.
const MaxWritePreview = 2000

// WriteFile creates a new file and returns a deterministic result. It never
// overwrites; missing parents are created with 0755.
func WriteFile(realPath, content string) (string, error) {
	return WriteFileAs(realPath, realPath, content)
}

// WriteFileAs is WriteFile creating realPath but naming it shownAs in the
// result and in errors. Secure Mode writes into the staging dir this way.
func WriteFileAs(realPath, shownAs, content string) (string, error) {
	if fi, err := os.Lstat(realPath); err == nil {
		if fi.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("write_file %q: target is a symlink, writing through symlinks is not allowed", shownAs)
		}
		return "", fmt.Errorf("write_file %q: file already exists, use edit_file to change it", shownAs)
	}

	dir := filepath.Dir(realPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("write_file %q: creating parent dirs: %w", shownAs, err)
	}

	// Re-check after MkdirAll: the file may have appeared between policy and exec.
	if fi, err := os.Lstat(realPath); err == nil {
		if fi.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("write_file %q: target is a symlink, writing through symlinks is not allowed", shownAs)
		}
		return "", fmt.Errorf("write_file %q: file already exists, use edit_file to change it", shownAs)
	}

	mode := os.FileMode(0o644)
	if harnessPermissions.IsSensitive(shownAs) {
		mode = 0o600
	}

	tmp, err := os.CreateTemp(dir, ".write-*")
	if err != nil {
		return "", fmt.Errorf("write_file %q: temp file: %w", shownAs, err)
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()

	if _, err := tmp.WriteString(content); err != nil {
		_ = tmp.Close()
		return "", fmt.Errorf("write_file %q: writing temp: %w", shownAs, err)
	}
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return "", fmt.Errorf("write_file %q: chmod temp: %w", shownAs, err)
	}
	if err := tmp.Close(); err != nil {
		return "", fmt.Errorf("write_file %q: closing temp: %w", shownAs, err)
	}
	if err := platform.Rename(tmpName, realPath); err != nil {
		return "", fmt.Errorf("write_file %q: creating file: %w", shownAs, err)
	}

	return FormatWriteResult(shownAs, filepath.Dir(shownAs), filepath.Base(shownAs), content), nil
}

// FormatWriteResult builds the deterministic WRITE_OK reply.
func FormatWriteResult(realPath, dir, file, content string) string {
	lines := 0
	if content != "" {
		lines = strings.Count(content, "\n")
		if !strings.HasSuffix(content, "\n") {
			lines++
		}
	}
	preview, truncated := content, false
	if len(preview) > MaxWritePreview {
		preview = preview[:MaxWritePreview]
		truncated = true
	}

	var b strings.Builder
	fmt.Fprintf(&b, "WRITE_OK path=%s dir=%s file=%s lines=%d bytes=%d\n", realPath, dir, file, lines, len(content))
	fmt.Fprintf(&b, "--- content:\n%s\n", preview)
	if truncated {
		fmt.Fprintf(&b, "[content truncated to %d chars]\n", MaxWritePreview)
	}
	fmt.Fprintf(&b, "This file was created with the content above in %s.", realPath)
	return b.String()
}
