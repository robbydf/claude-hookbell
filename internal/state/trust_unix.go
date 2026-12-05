//go:build unix

package state

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"github.com/gofrs/flock"
)

func newLock(path string) *flock.Flock {
	return flock.New(path, flock.SetFlag(os.O_CREATE|os.O_RDONLY|syscall.O_NOFOLLOW))
}

// CheckTrusted makes sure the state directory can safely carry two-way reply
// requests: it is created (mode 0700) when missing, and must be a real
// directory (not a symlink) owned by the current user. Group and other
// permission bits are removed. A directory owned by someone else is refused:
// its owner could forge or read pending requests.
func (s *Store) CheckTrusted() error {
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return err
	}
	fi, err := os.Lstat(s.dir)
	if err != nil {
		return err
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
		return fmt.Errorf("state directory %s is not a real directory (symlink or file)", filepath.Base(s.dir))
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("cannot determine the owner of the state directory")
	}
	if int(st.Uid) != os.Getuid() {
		return fmt.Errorf("state directory %s is owned by uid %d, not by the current user", s.dir, st.Uid)
	}
	if fi.Mode().Perm()&0o077 != 0 {
		// Open without following symlinks and chmod the descriptor, so a swap
		// after the Lstat cannot redirect the chmod.
		d, err := os.OpenFile(s.dir, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
		if err != nil {
			return err
		}
		defer func() { _ = d.Close() }()
		if err := d.Chmod(0o700); err != nil {
			return fmt.Errorf("state directory %s is accessible to others and cannot be fixed: %w", s.dir, err)
		}
	}
	return nil
}
