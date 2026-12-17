//go:build darwin

package idle

import (
	"context"
	"time"
)

type darwinDetector struct{}

// Detect returns the macOS detector.
func Detect() Detector { return darwinDetector{} }

func (darwinDetector) Method() string { return "macOS ioreg HIDIdleTime" }

func (darwinDetector) Idle(ctx context.Context) (time.Duration, error) {
	out, err := run(ctx, 2*time.Second, "ioreg", "-c", "IOHIDSystem", "-d", "4", "-r", "-k", "HIDIdleTime")
	if err != nil {
		return 0, err
	}
	return parseIoreg(out)
}

// Locked reads IOConsoleLocked / CGSSessionScreenIsLocked from the IORegistry
// root, which only appears while the console session is locked.
func (darwinDetector) Locked(ctx context.Context) (bool, error) {
	out, err := run(ctx, 2*time.Second, "ioreg", "-n", "Root", "-d1")
	if err != nil {
		return false, err
	}
	return parseIoregLocked(out)
}
