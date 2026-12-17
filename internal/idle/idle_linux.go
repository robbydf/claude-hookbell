//go:build linux

package idle

import (
	"context"
	"encoding/base64"
	"os"
	"os/exec"
	"strings"
	"time"
	"unicode/utf16"
)

const wslScript = `Add-Type -TypeDefinition @"
using System;
using System.Runtime.InteropServices;
public static class HookbellIdle {
  [StructLayout(LayoutKind.Sequential)]
  struct LASTINPUTINFO { public uint cbSize; public uint dwTime; }
  [DllImport("user32.dll", SetLastError = true)] static extern bool GetLastInputInfo(ref LASTINPUTINFO p);
  public static uint IdleMs() {
    LASTINPUTINFO i = new LASTINPUTINFO();
    i.cbSize = (uint)Marshal.SizeOf(i);
    if (!GetLastInputInfo(ref i)) { throw new System.ComponentModel.Win32Exception(Marshal.GetLastWin32Error()); }
    return unchecked((uint)Environment.TickCount - i.dwTime);
  }
}
"@
[HookbellIdle]::IdleMs()`

func encodePS(script string) string {
	u := utf16.Encode([]rune(strings.ReplaceAll(script, "\r\n", "\n")))
	b := make([]byte, 0, len(u)*2)
	for _, c := range u {
		b = append(b, byte(c), byte(c>>8))
	}
	return base64.StdEncoding.EncodeToString(b)
}

type linuxDetector struct {
	method string
	probe  func(context.Context) (time.Duration, error)
	lock   func(context.Context) (bool, error) // nil: lock state unknown
}

// Locked reports the session lock state, or ErrUnavailable when this
// detector has no lock probe.
func (d linuxDetector) Locked(ctx context.Context) (bool, error) {
	if d.lock == nil {
		return false, ErrUnavailable
	}
	return d.lock(ctx)
}

// loginctlLocked reads the logind LockedHint of the current session. The hint
// is only set when the screen locker reports it (GNOME and KDE do; many
// standalone lockers do not), so "no" can be a false negative.
func loginctlLocked(ctx context.Context) (bool, error) {
	sid := os.Getenv("XDG_SESSION_ID")
	if sid == "" {
		sid = "auto"
	}
	out, err := run(ctx, 2*time.Second, "loginctl", "show-session", sid, "-p", "LockedHint", "--value")
	if err != nil {
		return false, err
	}
	return parseLockedHint(out)
}

// lockProbe returns loginctlLocked when loginctl is installed, else nil.
func lockProbe() func(context.Context) (bool, error) {
	if _, err := exec.LookPath("loginctl"); err != nil {
		return nil
	}
	return loginctlLocked
}

const wslLockScript = `[bool](Get-Process -Name LogonUI -ErrorAction SilentlyContinue)`

func wslLocked(ctx context.Context) (bool, error) {
	out, err := run(ctx, 8*time.Second, "powershell.exe", "-NoProfile", "-NonInteractive", "-EncodedCommand", encodePS(wslLockScript))
	if err != nil {
		return false, err
	}
	return parseBool(out)
}

func (d linuxDetector) Method() string { return d.method }
func (d linuxDetector) Idle(ctx context.Context) (time.Duration, error) {
	return d.probe(ctx)
}

// Detect picks WSL/PowerShell, X11/xprintidle, or reports unavailable.
func Detect() Detector {
	ver, _ := os.ReadFile("/proc/version")
	_, interopErr := os.Stat("/proc/sys/fs/binfmt_misc/WSLInterop")
	if isWSL(string(ver), interopErr == nil, os.Getenv("WSL_DISTRO_NAME")) {
		return linuxDetector{"WSL via powershell.exe GetLastInputInfo", func(ctx context.Context) (time.Duration, error) {
			// -EncodedCommand (UTF-16LE base64) avoids newline/quote mangling of
			// the multi-line here-string across the WSL interop boundary.
			// Add-Type compiles C#, which takes a second or two.
			out, err := run(ctx, 8*time.Second, "powershell.exe", "-NoProfile", "-NonInteractive", "-EncodedCommand", encodePS(wslScript))
			if err != nil {
				return 0, err
			}
			return parseMillis(out)
		}, wslLocked}
	}
	if os.Getenv("DISPLAY") != "" {
		if _, err := exec.LookPath("xprintidle"); err == nil {
			return linuxDetector{"X11 xprintidle", func(ctx context.Context) (time.Duration, error) {
				out, err := run(ctx, 2*time.Second, "xprintidle")
				if err != nil {
					return 0, err
				}
				return parseMillis(out)
			}, lockProbe()}
		}
	}
	return unavailable{}
}
