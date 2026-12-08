//go:build unix

package state

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"github.com/gofrs/flock"
)

func newLock(path string) Lock {
	return flock.New(path, flock.SetFlag(os.O_CREATE|os.O_RDONLY|syscall.O_NOFOLLOW))
}

// CheckTrusted makes sure the state directory can safely carry two-way reply
// requests: it is created (mode 0700) when missing, and must be a real
// directory (not a symlink) owned by the current user. Group and other
// permission bits are removed. A directory owned by someone else is refused:
// its owner could forge or read pending requests.
func (s *Store) CheckTrusted() error {
	if s.dir == "" {
		return ErrNoCacheDir
	}
	return CheckTrustedDir(s.dir)
}

// CheckTrustedDir applies the state directory trust check to any directory
// (the spool directory uses it): created 0700 when missing, must be a real
// directory owned by the current user, group/other bits removed.
func CheckTrustedDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := checkRealDir(dir); err != nil {
		return err
	}
	fi, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("cannot determine the owner of the state directory")
	}
	if int(st.Uid) != os.Getuid() {
		return fmt.Errorf("state directory %s is owned by uid %d, not by the current user", dir, st.Uid)
	}
	if fi.Mode().Perm()&0o077 != 0 {
		// Open without following symlinks and chmod the descriptor, so a swap
		// after the Lstat cannot redirect the chmod.
		d, err := os.OpenFile(dir, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
		if err != nil {
			return err
		}
		defer func() { _ = d.Close() }()
		if err := d.Chmod(0o700); err != nil {
			return fmt.Errorf("state directory %s is accessible to others and cannot be fixed: %w", dir, err)
		}
	}
	return nil
}

// OpenPrivateFile opens an existing file for reading without following a
// symlink, and requires it to be a regular file owned by the current user.
func OpenPrivateFile(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	fi, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !fi.Mode().IsRegular() || !ok || int(st.Uid) != os.Getuid() {
		_ = f.Close()
		return nil, fmt.Errorf("%s is not a regular file owned by the current user", filepath.Base(path))
	}
	return f, nil
}
