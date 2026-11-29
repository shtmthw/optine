package main

import (
	"bufio"
	"os"

	"github.com/mattthew/optine/internal/cli"
	"github.com/mattthew/optine/internal/harnessProxy"
)

func main() {
	// Inside a Secure Mode sandbox this binary is the network relay.
	if len(os.Args) > 1 && os.Args[1] == harnessProxy.RelayArg {
		os.Exit(harnessProxy.Relay(os.Args[2:]))
	}

	cli.Start(bufio.NewReader(os.Stdin))
}
