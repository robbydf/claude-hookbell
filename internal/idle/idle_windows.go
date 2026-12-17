//go:build windows

package idle

import (
	"context"
	"errors"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	user32               = windows.NewLazySystemDLL("user32.dll")
	kernel32             = windows.NewLazySystemDLL("kernel32.dll")
	procGetLastInputInfo = user32.NewProc("GetLastInputInfo")
	procGetTickCount     = kernel32.NewProc("GetTickCount")

	wtsapi32                        = windows.NewLazySystemDLL("wtsapi32.dll")
	procWTSQuerySessionInformationW = wtsapi32.NewProc("WTSQuerySessionInformationW")
	procWTSFreeMemory               = wtsapi32.NewProc("WTSFreeMemory")
)

const (
	wtsCurrentSession   = 0xFFFFFFFF
	wtsSessionInfoEx    = 25
	wtsSessionStateLock = 0 // WTSINFOEX_LEVEL1.SessionFlags: locked (Windows 8 and later)
	wtsSessionStateUnlk = 1
)

// wtsInfoExLevel1 mirrors the start of WTSINFOEXW (Level) followed by
// WTSINFOEX_LEVEL1_W up to SessionFlags.
type wtsInfoExLevel1 struct {
	Level        uint32
	SessionID    uint32
	SessionState uint32
	SessionFlags int32
}

// Locked reports whether the current session is locked, using
// WTSQuerySessionInformation(WTSSessionInfoEx). Windows 7 reports the flag
// inverted, so only Windows 8 and later are reliable.
func (winDetector) Locked(context.Context) (bool, error) {
	var buf unsafe.Pointer
	var n uint32
	r, _, callErr := procWTSQuerySessionInformationW.Call(0, wtsCurrentSession, wtsSessionInfoEx,
		uintptr(unsafe.Pointer(&buf)), uintptr(unsafe.Pointer(&n)))
	if r == 0 {
		if callErr == nil {
			callErr = errors.New("WTSQuerySessionInformation failed")
		}
		return false, callErr
	}
	defer procWTSFreeMemory.Call(uintptr(buf))
	if n < uint32(unsafe.Sizeof(wtsInfoExLevel1{})) {
		return false, errors.New("short WTSINFOEX result")
	}
	info := (*wtsInfoExLevel1)(buf)
	switch info.SessionFlags {
	case wtsSessionStateLock:
		return true, nil
	case wtsSessionStateUnlk:
		return false, nil
	}
	return false, ErrUnavailable
}

type lastInputInfo struct {
	cbSize uint32
	dwTime uint32
}

type winDetector struct{}

// Detect returns the Windows detector.
func Detect() Detector { return winDetector{} }

func (winDetector) Method() string { return "windows GetLastInputInfo" }

func (winDetector) Idle(context.Context) (time.Duration, error) {
	info := lastInputInfo{cbSize: uint32(unsafe.Sizeof(lastInputInfo{}))}
	r, _, callErr := procGetLastInputInfo.Call(uintptr(unsafe.Pointer(&info)))
	if r == 0 {
		if callErr == nil {
			callErr = errors.New("GetLastInputInfo failed")
		}
		return 0, callErr
	}
	tick, _, _ := procGetTickCount.Call()
	return tickDiff(uint32(tick), info.dwTime), nil
}
