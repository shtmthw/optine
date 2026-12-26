package main

import (
	"bufio"
	"os"

	"github.com/shtmthw/optine/internal/cli"
	"github.com/shtmthw/optine/internal/harnessSandbox"
)

func main() {
	if code, ok := harnessSandbox.RunHelper(os.Args[1:]); ok {
		os.Exit(code)
	}

	cli.Start(bufio.NewReader(os.Stdin))
}
