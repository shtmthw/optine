package platform

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"sync"

	"golang.org/x/sys/windows/registry"
)

// commandVar carries the command into bash, see BashCommand.
const commandVar = "OPTINE_COMMAND"

// BashCommand returns the command line that runs command in Git Bash, and
// variables to add to its environment.
//
// The command is not on the command line. Windows passes a command line as
// one string that each program splits itself, and Git Bash splits it by other
// rules than the ones Go quotes for (it also expands wildcards and @files in
// it), so bash could run something other than what was classified. A variable
// arrives unchanged.
func BashCommand(command string) (argv, env []string, err error) {
	root, err := gitRoot()
	if err != nil {
		return nil, nil, err
	}

	return []string{filepath.Join(root, "bin", "bash.exe"), "-c", `eval "$` + commandVar + `"`},
		[]string{commandVar + "=" + command}, nil
}

// systemVars are what Windows programs need to start, find their own files
// and keep their caches. They hold paths and machine facts, never keys.
var systemVars = []string{
	"SystemRoot", "SystemDrive", "windir", "ComSpec", "PATHEXT", "OS",
	"TEMP", "TMP", "USERNAME", "USERPROFILE", "HOMEDRIVE", "HOMEPATH",
	"APPDATA", "LOCALAPPDATA", "ProgramData", "ALLUSERSPROFILE", "PUBLIC",
	"ProgramFiles", "ProgramFiles(x86)", "ProgramW6432",
	"CommonProgramFiles", "CommonProgramFiles(x86)", "CommonProgramW6432",
	"NUMBER_OF_PROCESSORS", "PROCESSOR_ARCHITECTURE",
}

// SystemEnv returns the variables programs need on this platform beyond the
// ones CleanEnv always passes. HOME is set to the home dir the classifier
// expands ~ to, so bash cannot expand it to another one.
func SystemEnv() []string {
	var env []string
	for _, k := range systemVars {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	if home, err := os.UserHomeDir(); err == nil {
		env = append(env, "HOME="+home)
	}

	return env
}

// gitRoot is the Git for Windows folder, whose bash runs the commands. A
// "bash" found on PATH is not used: it is usually the one in System32, which
// runs commands inside WSL, on another filesystem.
var gitRoot = sync.OnceValues(findGitRoot)

func findGitRoot() (string, error) {
	var candidates []string

	// git.exe is in <root>\cmd, <root>\bin or <root>\mingw64\bin.
	if git, err := exec.LookPath("git"); err == nil {
		dir := filepath.Dir(git)
		candidates = append(candidates, filepath.Dir(dir), filepath.Dir(filepath.Dir(dir)))
	}

	// The installer records where it installed, for all users or for this one.
	for _, hive := range []registry.Key{registry.LOCAL_MACHINE, registry.CURRENT_USER} {
		key, err := registry.OpenKey(hive, `SOFTWARE\GitForWindows`, registry.QUERY_VALUE|registry.WOW64_64KEY)
		if err != nil {
			continue
		}
		if path, _, err := key.GetStringValue("InstallPath"); err == nil {
			candidates = append(candidates, path)
		}
		_ = key.Close()
	}

	// Scoop puts only a shim on PATH and writes no registry key.
	if home, err := os.UserHomeDir(); err == nil {
		candidates = append(candidates, filepath.Join(home, "scoop", "apps", "git", "current"))
	}

	for _, root := range candidates {
		if isFile(filepath.Join(root, "bin", "bash.exe")) && isFile(filepath.Join(root, "usr", "bin", "bash.exe")) {
			if real, err := EvalSymlinks(root); err == nil {
				return real, nil
			}
		}
	}

	return "", errors.New("Git Bash was not found; install Git for Windows (https://git-scm.com/download/win) and restart optine")
}

func isFile(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.Mode().IsRegular()
}
