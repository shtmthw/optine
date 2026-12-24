package harnessPermissions

import (
	"path/filepath"

	"github.com/shtmthw/optine/internal/platform"
)

// SavedToolOutputDirName holds, per session, tool output too large for the
// context window, saved in full.
const SavedToolOutputDirName = "savedToolOutput"

// SavedToolOutputRoot is <config dir>/savedToolOutput, or "" without a config
// dir.
func SavedToolOutputRoot() string {
	if AuthPath == "" {
		return ""
	}

	return filepath.Join(filepath.Dir(AuthPath), SavedToolOutputDirName)
}

// InsideSavedToolOutput reports whether the resolved realPath is in the saved
// output folder, which the model may read without approval.
func InsideSavedToolOutput(realPath string) bool {
	root := SavedToolOutputRoot()
	if root == "" {
		return false
	}
	if real, err := platform.EvalSymlinks(root); err == nil {
		root = real
	}

	return InsideRoot(root, realPath)
}
