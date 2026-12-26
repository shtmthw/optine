//go:build !windows

package main

import "testing"

// useSetup has nothing to do: only Windows needs a setup for Secure Mode.
func useSetup(*testing.T, string) {}
