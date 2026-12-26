//go:build !darwin

package harnessSandbox

import "os"

// cloneIn reports that rel has to be copied.
func cloneIn(*os.Root, string, string) bool { return false }

// unlockIn has nothing to do: only macOS lets a user lock a file.
func unlockIn(*os.Root, string) {}
