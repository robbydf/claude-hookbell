// Package fsutil holds small filesystem helpers shared across hookbell.
package fsutil

import (
	"errors"
	"os"
	"runtime"
	"syscall"
	"time"
)

// Windows error numbers that signal a transient lock on the rename target
// (antivirus, indexers, sync agents): ERROR_ACCESS_DENIED,
// ERROR_SHARING_VIOLATION and ERROR_LOCK_VIOLATION.
const (
	errAccessDenied     = syscall.Errno(5)
	errSharingViolation = syscall.Errno(32)
	errLockViolation    = syscall.Errno(33)
)

func retryable(err error) bool {
	var en syscall.Errno
	if !errors.As(err, &en) {
		return false
	}
	return en == errAccessDenied || en == errSharingViolation || en == errLockViolation
}

// retry runs fn up to attempts times, sleeping with a doubling backoff that
// starts at 10ms and is capped at 100ms, while fn fails with a retryable
// error. The last error is returned.
func retry(fn func() error, attempts int, sleep func(time.Duration)) error {
	delay := 10 * time.Millisecond
	var err error
	for i := 0; i < attempts; i++ {
		if err = fn(); err == nil || !retryable(err) {
			return err
		}
		if i < attempts-1 {
			sleep(delay)
			delay = min(delay*2, 100*time.Millisecond)
		}
	}
	return err
}

func rename(oldpath, newpath string, attempts int) error {
	if runtime.GOOS != "windows" {
		return os.Rename(oldpath, newpath)
	}
	return retry(func() error { return os.Rename(oldpath, newpath) }, attempts, time.Sleep)
}

// Rename is os.Rename. On Windows it retries briefly (under ~0.5s in total)
// on access-denied and sharing-violation errors; elsewhere it is a plain call.
func Rename(oldpath, newpath string) error { return rename(oldpath, newpath, 8) }

// RenameLong is Rename with a longer retry budget (about 2s), for interactive
// commands such as install that can afford to wait.
func RenameLong(oldpath, newpath string) error { return rename(oldpath, newpath, 24) }
