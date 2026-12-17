// Package idle reports how long the user has been away from the keyboard and
// mouse, using whatever mechanism the OS offers. Probes are slow-ish (up to a
// few seconds on WSL) and must only run in the detached delivery process.
package idle

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// ErrUnavailable means idle time cannot be determined on this system.
var ErrUnavailable = errors.New("idle detection unavailable")

// Detector measures user idle time.
type Detector interface {
	// Method describes the mechanism in use (for diagnostics).
	Method() string
	// Idle returns how long the user has been idle.
	Idle(ctx context.Context) (time.Duration, error)
}

// Locker is optionally implemented by a Detector that can tell whether the
// screen or session is locked.
type Locker interface {
	// Locked reports whether the session is locked. ErrUnavailable (or any
	// other error) means the lock state is unknown.
	Locked(ctx context.Context) (bool, error)
}

// Locked reports the lock state via d when d can tell. A Detector without
// lock support returns ErrUnavailable.
func Locked(ctx context.Context, d Detector) (bool, error) {
	if l, ok := d.(Locker); ok {
		return l.Locked(ctx)
	}
	return false, ErrUnavailable
}

type fixed struct {
	d   time.Duration
	err error
}

// Fixed returns a Detector with a canned result, for tests.
func Fixed(d time.Duration, err error) Detector { return fixed{d, err} }

func (f fixed) Method() string                              { return "fixed" }
func (f fixed) Idle(context.Context) (time.Duration, error) { return f.d, f.err }

type fixedLock struct {
	Detector
	locked bool
	err    error
}

// FixedLock wraps d with a canned lock state, for tests.
func FixedLock(d Detector, locked bool, err error) Detector { return fixedLock{d, locked, err} }

func (f fixedLock) Locked(context.Context) (bool, error) { return f.locked, f.err }

type unavailable struct{}

func (unavailable) Method() string { return "unavailable" }
func (unavailable) Idle(context.Context) (time.Duration, error) {
	return 0, ErrUnavailable
}

var hidIdleRe = regexp.MustCompile(`"HIDIdleTime"\s*=\s*(\d+)`)

// parseIoreg extracts HIDIdleTime (nanoseconds) from ioreg output.
func parseIoreg(out string) (time.Duration, error) {
	m := hidIdleRe.FindStringSubmatch(out)
	if m == nil {
		return 0, errors.New("HIDIdleTime not found in ioreg output")
	}
	ns, err := strconv.ParseUint(m[1], 10, 63)
	if err != nil {
		return 0, fmt.Errorf("parse HIDIdleTime: %w", err)
	}
	return time.Duration(ns), nil
}

// parseMillis parses a single non-negative integer number of milliseconds,
// tolerating surrounding whitespace (and a leading BOM or CR from PowerShell).
func parseMillis(out string) (time.Duration, error) {
	s := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(out), "\ufeff"))
	// Use the last non-empty line in case of stray output.
	if lines := strings.Split(s, "\n"); len(lines) > 1 {
		s = strings.TrimSpace(lines[len(lines)-1])
	}
	ms, err := strconv.ParseUint(s, 10, 53)
	if err != nil {
		return 0, fmt.Errorf("parse idle milliseconds: %w", err)
	}
	return time.Duration(ms) * time.Millisecond, nil
}

// isWSL reports whether the system looks like Windows Subsystem for Linux,
// given the contents of /proc/version, whether the WSLInterop file exists,
// and the WSL_DISTRO_NAME environment value.
func isWSL(procVersion string, interopExists bool, distroEnv string) bool {
	if interopExists || distroEnv != "" {
		return true
	}
	return strings.Contains(strings.ToLower(procVersion), "microsoft")
}

// tickDiff returns now-last with uint32 wraparound, as milliseconds.
func tickDiff(now, last uint32) time.Duration {
	return time.Duration(now-last) * time.Millisecond
}

var ioLockedRe = regexp.MustCompile(`"(?:IOConsoleLocked|CGSSessionScreenIsLocked)"\s*=\s*(Yes|No|true|false|1|0)\b`)

// parseIoregLocked reports whether `ioreg -n Root -d1` output says the macOS
// console session is locked. Output without a lock key means unlocked on macOS
// (the key only appears while locked), so only an empty output is an error.
func parseIoregLocked(out string) (bool, error) {
	if strings.TrimSpace(out) == "" {
		return false, errors.New("empty ioreg output")
	}
	for _, m := range ioLockedRe.FindAllStringSubmatch(out, -1) {
		switch strings.ToLower(m[1]) {
		case "yes", "true", "1":
			return true, nil
		}
	}
	return false, nil
}

// parseLockedHint parses `loginctl show-session -p LockedHint --value` output.
func parseLockedHint(out string) (bool, error) {
	switch s := strings.ToLower(strings.TrimSpace(out)); s {
	case "yes", "true", "1":
		return true, nil
	case "no", "false", "0":
		return false, nil
	default:
		return false, fmt.Errorf("unexpected LockedHint %q", s)
	}
}

// parseBool parses a PowerShell True/False line (last non-empty line wins).
func parseBool(out string) (bool, error) {
	s := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(out), "\ufeff"))
	if lines := strings.Split(s, "\n"); len(lines) > 1 {
		s = strings.TrimSpace(lines[len(lines)-1])
	}
	switch strings.ToLower(s) {
	case "true":
		return true, nil
	case "false":
		return false, nil
	}
	return false, fmt.Errorf("unexpected boolean %q", s)
}
