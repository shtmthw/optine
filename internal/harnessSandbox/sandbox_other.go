//go:build !linux && !darwin && !windows

package harnessSandbox

import (
	"context"
	"time"
)

// Check reports that Secure Mode has no sandbox to use here.
func Check() (tool, version string, err error) { return "", "", errUnsupported }

func runHelper([]string) (code int, ok bool) { return 0, false }

func systemPaths() []string { return nil }

// Notes tells the model what else to expect in the sandbox.
func (sb *Sandbox) Notes() string { return "" }

func (sb *Sandbox) prepare() error { return errUnsupported }

// Exec runs nothing: without a sandbox a command must not run at all.
func (sb *Sandbox) Exec(context.Context, string, time.Duration) (string, int) {
	return "not run: " + errUnsupported.Error(), -1
}
