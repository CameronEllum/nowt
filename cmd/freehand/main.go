package main

import (
	"os"

	"freehand/internal/cli"
	"freehand/internal/daemon"
	"freehand/internal/tui"
)

func main() {
	cli.RunWebFunc = daemon.RunWebCLI
	cli.RunInteractiveFunc = tui.RunInteractive
	os.Exit(cli.Main(os.Args[1:]))
}
