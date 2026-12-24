package main

import (
	"os"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

// startInTerminal starts bin in dir in a new pseudo console. os/exec cannot
// attach a process to one, so this calls CreateProcess.
func startInTerminal(bin, dir string, env []string) (*terminal, error) {
	inRead, inWrite, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	outRead, outWrite, err := os.Pipe()
	if err != nil {
		return nil, err
	}

	var console windows.Handle
	if err := windows.CreatePseudoConsole(windows.Coord{X: cols, Y: rows}, windows.Handle(inRead.Fd()), windows.Handle(outWrite.Fd()), 0, &console); err != nil {
		return nil, err
	}
	// The console has its own copies.
	_ = inRead.Close()
	_ = outWrite.Close()

	attrs, err := windows.NewProcThreadAttributeList(1)
	if err != nil {
		return nil, err
	}
	defer attrs.Delete()
	// This attribute takes the handle itself where others take a pointer.
	value := *(*unsafe.Pointer)(unsafe.Pointer(&console))
	if err := attrs.Update(windows.PROC_THREAD_ATTRIBUTE_PSEUDOCONSOLE, value, unsafe.Sizeof(console)); err != nil {
		return nil, err
	}

	startup := windows.StartupInfoEx{ProcThreadAttributeList: attrs.List()}
	startup.Cb = uint32(unsafe.Sizeof(startup))
	// Without this the child takes over the test's own redirected handles.
	startup.Flags = windows.STARTF_USESTDHANDLES

	commandLine, err := windows.UTF16PtrFromString(windows.ComposeCommandLine([]string{bin}))
	if err != nil {
		return nil, err
	}
	workDir, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return nil, err
	}
	var block []uint16
	for _, kv := range env {
		if strings.HasPrefix(kv, "=") {
			continue // cmd.exe's per-drive directories
		}
		s, err := windows.UTF16FromString(kv)
		if err != nil {
			return nil, err
		}
		block = append(block, s...)
	}
	block = append(block, 0)

	var proc windows.ProcessInformation
	flags := uint32(windows.CREATE_UNICODE_ENVIRONMENT | windows.EXTENDED_STARTUPINFO_PRESENT)
	if err := windows.CreateProcess(nil, commandLine, nil, nil, false, flags, &block[0], workDir, &startup.StartupInfo, &proc); err != nil {
		return nil, err
	}
	_ = windows.CloseHandle(proc.Thread)

	return &terminal{
		in:  inWrite,
		out: outRead,
		resize: func(cols, rows int) error {
			return windows.ResizePseudoConsole(console, windows.Coord{X: int16(cols), Y: int16(rows)})
		},
		wait: func() (int, error) {
			if _, err := windows.WaitForSingleObject(proc.Process, windows.INFINITE); err != nil {
				return 0, err
			}
			var code uint32
			err := windows.GetExitCodeProcess(proc.Process, &code)
			return int(code), err
		},
		kill: func() {
			_ = windows.TerminateProcess(proc.Process, 1)
			_, _ = windows.WaitForSingleObject(proc.Process, windows.INFINITE)
			windows.ClosePseudoConsole(console)
			_ = inWrite.Close()
			_ = outRead.Close()
		},
	}, nil
}
