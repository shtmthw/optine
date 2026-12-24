package harnessPermissions

import (
	"bufio"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/shtmthw/optine/internal/platform"
)

var ErrReadDenied = errors.New("read request has been denied by the user")

// pathArgument pulls the required path out of the model's read_file arguments.
func pathArgument(arguments map[string]any) (string, error) {
	rawPath, ok := arguments["path"]
	if !ok {
		return "", errors.New("read_file: missing path argument")
	}

	path, ok := rawPath.(string)
	if !ok {
		return "", fmt.Errorf("read_file: path must be a string, got %T", rawPath)
	}

	path = strings.TrimSpace(path)
	if path == "" {
		return "", errors.New("read_file: path cannot be empty")
	}

	return path, nil
}

// readAsk prompts for read_file.
func readAsk(reader *bufio.Reader, realPath, prompt string) (Answer, error) {
	return AskFunc("read_file", reader, map[string]any{"path": realPath}, prompt)
}

// ReadFilePolicy resolves and approves a read target.
func ReadFilePolicy(arguments map[string]any, reader *bufio.Reader) (string, error) {
	return ReadFilePolicyIn(HostFS, arguments, reader)
}

// ReadFilePolicyIn is ReadFilePolicy with the path resolved through fsys.
func ReadFilePolicyIn(fsys FS, arguments map[string]any, reader *bufio.Reader) (string, error) {
	path, err := pathArgument(arguments)
	if err != nil {
		return "", err
	}

	if path, err = platform.ToolPath(path); err != nil {
		return "", fmt.Errorf("read_file: %w", err)
	}
	absPath, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("resolving path %q: %w", path, err)
	}

	realPath, err := fsys.EvalSymlinks(absPath)
	if err != nil {
		return "", fmt.Errorf("resolving path %q: %w", path, err)
	}

	realDir := filepath.Dir(realPath)

	// Sensitive files always prompt, even when their directory is approved.
	if IsSensitive(realPath) {
		answer, err := readAsk(reader, realPath,
			fmt.Sprintf("Wants to read a sensitive file %q. Allow it?", realPath))
		if err != nil {
			return "", err
		}

		switch answer {
		case Once:
			return realPath, nil

		case Remember:
			approvedDirs[realDir] = true
			return realPath, nil

		default:
			return "", fmt.Errorf("read_file %q: %w", realPath, ErrReadDenied)
		}
	}

	// Saved tool output is output the model was already given.
	if approvedDirs[realDir] || InsideSavedToolOutput(realPath) {
		return realPath, nil
	}

	answer, err := readAsk(reader, realPath,
		fmt.Sprintf("Wants to read file. Choosing always permits all file tools and safe bash commands directly in %s for this session.", realDir))
	if err != nil {
		return "", err
	}

	switch answer {
	case Once:
		return realPath, nil

	case Remember:
		approvedDirs[realDir] = true
		return realPath, nil

	default:
		return "", fmt.Errorf(
			"read_file %q: %w",
			realPath,
			ErrReadDenied,
		)
	}
}
