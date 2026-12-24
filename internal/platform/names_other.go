//go:build !darwin && !windows

package platform

// FoldName returns name in a form that is equal for two names that can open
// the same file. Linux filesystems tell names apart by case.
func FoldName(name string) string { return name }

// SystemLink reports whether path is a link that is part of the system.
func SystemLink(string) bool { return false }
