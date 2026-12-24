// Package platform holds what differs between Linux, macOS and Windows: which
// bash runs and with what environment, how a command's whole process tree is
// killed, how a path typed for bash maps to a host path, how links and names
// are compared, file locks and replacing a file.
//
// The policy itself lives in harnessPermissions and is the same everywhere.
// On Linux every function here does exactly what the callers did inline
// before, so nothing changes there.
package platform
