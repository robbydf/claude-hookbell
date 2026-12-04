//go:build windows

package cli

import (
	"os/exec"
	"syscall"
)

const (
	detachedProcess     = 0x00000008
	createNewProcessGrp = 0x00000200
)

// detach starts the child without a console (DETACHED_PROCESS) so CreateProcess
// returns quickly. Console subprocesses of the detached child (git) must use
// procutil.HideWindow, which gives each its own hidden console.
func detach(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: detachedProcess | createNewProcessGrp,
	}
}
