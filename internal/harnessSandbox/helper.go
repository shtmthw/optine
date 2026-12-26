package harnessSandbox

// RunHelper runs the part of the sandbox that is a process of its own, when
// args (os.Args without the program) ask for one: this binary doubles as the
// network relay on Linux, and as the launcher and the setup on Windows. It
// reports the exit code, and false when args are not for it. Test binaries
// that run commands in a sandbox must call it first in TestMain.
func RunHelper(args []string) (code int, ok bool) {
	if len(args) == 0 {
		return 0, false
	}

	return runHelper(args)
}
