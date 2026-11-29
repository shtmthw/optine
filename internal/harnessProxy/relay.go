package harnessProxy

import (
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"syscall"
)

// RelayArg is the hidden subcommand that runs the relay inside the sandbox:
//
//	optine __relay SOCKET ADDR DIR -- COMMAND...
//
// The optine binary is bind-mounted read-only into the sandbox, so there is
// no socat dependency. It starts in an empty directory, because optine's
// package init walks the current directory, and runs COMMAND in DIR.
const RelayArg = "__relay"

// RelayAddr is where the relay listens inside the sandbox's own network
// namespace, which has nothing but loopback.
const RelayAddr = "127.0.0.1:3128"

// Relay listens on ADDR, forwards every connection to the proxy's unix
// SOCKET, runs COMMAND in DIR, and returns its exit code. The sandbox's pid
// namespace ends with COMMAND, taking the relay and anything left behind
// with it.
func Relay(args []string) int {
	if len(args) < 5 || args[3] != "--" {
		fmt.Fprintln(os.Stderr, "optine relay: usage: "+RelayArg+" SOCKET ADDR DIR -- COMMAND...")
		return 2
	}
	socket, addr, dir, argv := args[0], args[1], args[2], args[4:]

	ln, err := net.Listen("tcp", addr)
	if err != nil {
		fmt.Fprintf(os.Stderr, "optine relay: %v\n", err)
		return 2
	}
	defer ln.Close()

	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go relayConn(c, socket)
		}
	}()

	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = dir
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	err = cmd.Run()

	var ee *exec.ExitError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &ee):
		if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			return 128 + int(ws.Signal())
		}
		return ee.ExitCode()
	default:
		fmt.Fprintf(os.Stderr, "optine relay: %v\n", err)
		return 127
	}
}

func relayConn(c net.Conn, socket string) {
	defer c.Close()

	u, err := net.Dial("unix", socket)
	if err != nil {
		return
	}
	defer u.Close()

	pipe(c, u, nil)
}
