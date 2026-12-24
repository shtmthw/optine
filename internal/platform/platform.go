// Package platform holds what differs between Linux, macOS and Windows: which
// bash runs and with what environment, how a command's whole process tree is
// killed, how a path typed for bash maps to a host path, how links and names
// are compared, file locks and replacing a file.
//
// The policy itself lives in harnessPermissions and is the same everywhere.
// On Linux every function here does exactly what the callers did inline
// before, so nothing changes there.
package platform

import (
	"strings"
	"unicode"
)

// foldCase maps names that differ only in case to the same string. It folds
// the way strings.EqualFold compares, so .ſsh (long s) folds like .ssh: a
// case-insensitive filesystem opens the same file for both.
func foldCase(s string) string {
	return strings.Map(func(r rune) rune {
		low := r
		for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
			low = min(low, f)
		}
		return low
	}, s)
}
