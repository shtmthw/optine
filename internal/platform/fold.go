//go:build darwin || windows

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
