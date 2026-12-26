//go:build !windows

package harnessSandbox

import "errors"

// Setup prepares this computer for Secure Mode. Only Windows needs that.
func Setup() error { return errors.New("secure mode needs no setup on this system") }
