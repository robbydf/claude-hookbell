//go:build !windows

package cli

import (
	"os"
	"syscall"
)

// termSignals are what Claude Code sends a hook that lost the race (the user
// answered No/Esc in the terminal) or that exceeded its timeout.
var termSignals = []os.Signal{os.Interrupt, syscall.SIGTERM, syscall.SIGHUP}
