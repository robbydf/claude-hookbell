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
		}}
	}
	if os.Getenv("DISPLAY") != "" {
		if _, err := exec.LookPath("xprintidle"); err == nil {
			return linuxDetector{"X11 xprintidle", func(ctx context.Context) (time.Duration, error) {
				out, err := run(ctx, 2*time.Second, "xprintidle")
				if err != nil {
					return 0, err
				}
				return parseMillis(out)
			}}
		}
	}
	return unavailable{}
}
