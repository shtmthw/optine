package platform

import (
	"fmt"
	"os/exec"
	"sync/atomic"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// StartTree starts cmd so that kill, which is also what cancelling cmd's
// context does, ends every process cmd started: here, a job object, which
// children join by themselves and cannot leave. Call release after cmd.Wait.
//
// The process starts suspended and only runs once it is in the job, so
// nothing it starts can be missed. It gets no console window, and so no
// access to the terminal optine is drawing in.
func StartTree(cmd *exec.Cmd) (kill func() error, release func(), err error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil, nil, fmt.Errorf("creating a job object: %w", err)
	}
	release = func() { _ = windows.CloseHandle(job) }

	// A cancel can land before the process is in the job; killed makes sure
	// it is not lost.
	var killed atomic.Bool
	kill = func() error {
		killed.Store(true)
		return windows.TerminateJobObject(job, 1)
	}

	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: windows.CREATE_SUSPENDED | windows.CREATE_NO_WINDOW,
	}
	cmd.Cancel = kill

	if err := cmd.Start(); err != nil {
		release()
		return nil, nil, err
	}

	var assignErr error
	err = cmd.Process.WithHandle(func(h uintptr) {
		assignErr = windows.AssignProcessToJobObject(job, windows.Handle(h))
	})
	if err == nil {
		err = assignErr
	}
	if err == nil && !killed.Load() {
		err = resume(uint32(cmd.Process.Pid))
	}
	if err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		release()
		return nil, nil, fmt.Errorf("starting in a job object: %w", err)
	}
	if killed.Load() {
		_ = windows.TerminateJobObject(job, 1)
	}

	return kill, release, nil
}

// resume starts the threads of a process created suspended. os/exec does not
// expose the thread it created, so it is looked up.
func resume(pid uint32) error {
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPTHREAD, 0)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(snapshot)

	resumed := false
	entry := windows.ThreadEntry32{Size: uint32(unsafe.Sizeof(windows.ThreadEntry32{}))}
	for err = windows.Thread32First(snapshot, &entry); err == nil; err = windows.Thread32Next(snapshot, &entry) {
		if entry.OwnerProcessID != pid {
			continue
		}
		thread, err := windows.OpenThread(windows.THREAD_SUSPEND_RESUME, false, entry.ThreadID)
		if err != nil {
			return err
		}
		_, err = windows.ResumeThread(thread)
		_ = windows.CloseHandle(thread)
		if err != nil {
			return err
		}
		resumed = true
	}
	if !resumed {
		return fmt.Errorf("no thread found for process %d", pid)
	}

	return nil
}
