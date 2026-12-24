//go:build unix

package platform

// BashCommand returns the command line that runs command in bash, and
// variables to add to its environment.
func BashCommand(command string) (argv, env []string, err error) {
	return []string{"bash", "-c", command}, nil, nil
}

// SystemEnv returns the variables programs need on this platform beyond the
// ones CleanEnv always passes.
func SystemEnv() []string { return nil }
