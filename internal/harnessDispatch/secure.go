package harnessDispatch

import (
	"bufio"
	"context"
	"log"
	"os"
	"path/filepath"
	"strings"

	"github.com/shtmthw/optine/internal/dataTypes"
	"github.com/shtmthw/optine/internal/harnessMemory"
	"github.com/shtmthw/optine/internal/harnessPermissions"
	"github.com/shtmthw/optine/internal/harnessSandbox"
	"github.com/shtmthw/optine/internal/harnessTools"
	"github.com/shtmthw/optine/internal/platform"
)

// Secure Mode branches of the file tools. They run the same policies, with
// paths checked through the sandbox view (the staged changes over the
// workspace), read the staged copy when there is one, and write only into
// the staging dir. Nothing here touches the real workspace.

// casualMemory reports whether path is the memory notebook itself, the
// regular single-linked file optine keeps it in, and returns its path. In
// Secure Mode the agent may read and edit exactly this file in place without
// a prompt; every other path outside the workspace stays refused. A symlink
// or hardlink at that path is not the notebook and is refused like any other.
func casualMemory(path string) (string, bool) {
	if path == "" {
		return "", false
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", false
	}
	mem, err := harnessMemory.CasualMemoryPath()
	if err != nil {
		return "", false
	}

	same := filepath.Clean(abs) == filepath.Clean(mem)
	if !same && filepath.Base(abs) == filepath.Base(mem) {
		a, errA := platform.EvalSymlinks(filepath.Dir(abs))
		m, errM := platform.EvalSymlinks(filepath.Dir(mem))
		same = errA == nil && errM == nil && a == m
	}
	if !same {
		return "", false
	}

	fi, err := os.Lstat(abs)
	if err != nil || !fi.Mode().IsRegular() {
		return "", false
	}
	if links, ok := platform.LinkCount(abs, fi); !ok || links != 1 {
		return "", false
	}

	return abs, true
}

// editCasualMemory edits the memory notebook in place, without a prompt.
func editCasualMemory(ctx context.Context, mem string, call *dataTypes.NativeLLMResponse, doAppend bool) (string, error) {
	_, oldString, newString, err := harnessPermissions.EditArguments(call.Arguments, doAppend)
	if err != nil {
		return "", err
	}
	if ctx.Err() != nil {
		auditFileTool("edit_file", call.Arguments, mem, filepath.Dir(mem), "deny", "user", ErrInterrupted.Error())
		return "", ErrInterrupted
	}

	info, err := harnessTools.EditFile(mem, oldString, newString, doAppend)
	if err != nil {
		auditFileTool("edit_file", call.Arguments, mem, filepath.Dir(mem), "deny", "policy", err.Error())
		return "", err
	}
	auditFileTool("edit_file", call.Arguments, mem, filepath.Dir(mem), "exit_after_execution", "rule", "secure mode: the memory notebook is edited in place without a prompt")

	return info, nil
}

func modelPath(call *dataTypes.NativeLLMResponse) string {
	p, _ := call.Arguments["path"].(string)
	return strings.TrimSpace(p)
}

func secureRead(sb *harnessSandbox.Sandbox, reader *bufio.Reader, call *dataTypes.NativeLLMResponse, startLine, endLine int) (string, error) {
	if err := sb.CheckRead(modelPath(call)); err != nil {
		return "", err
	}

	realPath, err := harnessPermissions.ReadFilePolicyIn(sb.FS(), call.Arguments, reader)
	if err != nil {
		return "", err
	}

	return sb.Read(realPath, func(host string) (string, error) {
		return harnessTools.ReadFileAs(host, realPath, startLine, endLine)
	})
}

func secureWrite(ctx context.Context, sb *harnessSandbox.Sandbox, reader *bufio.Reader, call *dataTypes.NativeLLMResponse) (string, error) {
	if err := sb.CheckWrite("write_file", modelPath(call)); err != nil {
		return denied("write_file", call, err)
	}
	realPath, content, err := harnessPermissions.WriteFilePolicyIn(sb.FS(), call.Arguments, reader)
	if err != nil {
		return denied("write_file", call, err)
	}

	return stage(ctx, sb, "write_file", call, realPath, false, func(staged, _ string) (string, error) {
		return harnessTools.WriteFileAs(staged, realPath, content)
	})
}

func secureEdit(ctx context.Context, sb *harnessSandbox.Sandbox, reader *bufio.Reader, call *dataTypes.NativeLLMResponse, doAppend bool) (string, error) {
	if err := sb.CheckWrite("edit_file", modelPath(call)); err != nil {
		return denied("edit_file", call, err)
	}
	realPath, oldString, newString, err := harnessPermissions.EditFilePolicyIn(sb.FS(), call.Arguments, reader, doAppend)
	if err != nil {
		return denied("edit_file", call, err)
	}

	return stage(ctx, sb, "edit_file", call, realPath, true, func(staged, lock string) (string, error) {
		return harnessTools.EditFileAs(staged, realPath, lock, oldString, newString, doAppend)
	})
}

// denied audits and returns a refused write_file or edit_file call.
func denied(tool string, call *dataTypes.NativeLLMResponse, err error) (string, error) {
	auditFileTool(tool, call.Arguments, "", "", "deny", fileDenyBy(err), err.Error())
	return "", err
}

// stage checks realPath, the target the policy approved, against the
// sandbox once more, then runs change on its copy in the staging dir (see
// Sandbox.Stage) and audits the outcome.
func stage(ctx context.Context, sb *harnessSandbox.Sandbox, tool string, call *dataTypes.NativeLLMResponse, realPath string, copyUp bool, change func(staged, lock string) (string, error)) (string, error) {
	if err := sb.CheckWrite(tool, realPath); err != nil {
		return denied(tool, call, err)
	}
	if ctx.Err() != nil {
		auditFileTool(tool, call.Arguments, realPath, filepath.Dir(realPath), "deny", "user", ErrInterrupted.Error())
		return "", ErrInterrupted
	}

	info, err := sb.Stage(realPath, copyUp, change)
	if err != nil {
		log.Println(err)
		auditFileTool(tool, call.Arguments, realPath, filepath.Dir(realPath), "deny", "policy", err.Error())
		return "", err
	}
	auditFileTool(tool, call.Arguments, realPath, filepath.Dir(realPath), "exit_after_execution", "", "secure mode: staged for review")

	return info, nil
}
