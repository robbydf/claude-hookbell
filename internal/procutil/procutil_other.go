//go:build !windows

// Package procutil holds small helpers for spawning subprocesses.
package procutil

import "os/exec"

// HideWindow stops cmd from opening a visible console window on Windows. It
// is a no-op on other platforms.
func HideWindow(*exec.Cmd) {}
