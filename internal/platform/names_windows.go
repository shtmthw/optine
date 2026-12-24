package platform

import "strings"

// FoldName returns name in a form that is equal for two names that can open
// the same file. Windows ignores case, and dots and spaces at the end.
func FoldName(name string) string { return foldCase(strings.TrimRight(name, ". ")) }

// SystemLink reports whether path is a link that is part of the system.
func SystemLink(string) bool { return false }
