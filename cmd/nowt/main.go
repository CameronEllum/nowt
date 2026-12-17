package main

import (
	"os"

	"nowt/internal/cli"
	"nowt/internal/daemon"
	"nowt/internal/tui"
)

func main() {
	cli.RunWebFunc = daemon.RunWebCLI
	cli.RunInteractiveFunc = tui.RunInteractive
	os.Exit(cli.Main(os.Args[1:]))
}
