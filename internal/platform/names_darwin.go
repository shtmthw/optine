package platform

import "os"

// FoldName returns name in a form that is equal for two names that can open
// the same file. macOS volumes ignore case unless formatted otherwise.
func FoldName(name string) string { return foldCase(name) }

// SystemLink reports whether path is a link that is part of the system.
// macOS keeps /tmp, /var and /etc in /private, so every temp dir is under one.
func SystemLink(path string) bool {
	switch path {
	case "/tmp", "/var", "/etc":
		target, err := os.Readlink(path)
		return err == nil && (target == "private"+path || target == "/private"+path)
	}

	return false
}
