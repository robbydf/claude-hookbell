// Command hookbell sends mobile alerts for Claude Code hook events.
package main

import (
	"os"

	"github.com/robbydf/claude-hookbell/internal/cli"
)

func main() {
	os.Exit(cli.Run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}
