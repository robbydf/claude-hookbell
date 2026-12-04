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
)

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
