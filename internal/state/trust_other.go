//go:build !unix

package state

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/gofrs/flock"
)

// checkedLock refuses to lock through a symlink: there is no O_NOFOLLOW here,
// so the path is checked with Lstat before each acquisition.
type checkedLock struct {
	*flock.Flock
	path string
}

func newLock(path string) Lock { return &checkedLock{Flock: flock.New(path), path: path} }

func (l *checkedLock) Lock() error {
	if err := checkNotLink(l.path); err != nil {
		return err
	}
	return l.Flock.Lock()
}

func (l *checkedLock) RLock() error {
	if err := checkNotLink(l.path); err != nil {
		return err
	}
	return l.Flock.RLock()
}

func (l *checkedLock) TryLock() (bool, error) {
	if err := checkNotLink(l.path); err != nil {
		return false, err
	}
	return l.Flock.TryLock()
}

// CheckTrusted creates the state directory and requires it to be a real
// directory, not a symlink or other reparse point. Ownership and permission
// checks are unix-only: there is no uid or mode to verify here, and the
// per-user profile directory's ACLs apply instead.
func (s *Store) CheckTrusted() error {
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return err
	}
	return checkRealDir(s.dir)
}

// checkNotLink fails when path exists and is a symlink or other reparse point
// (a Windows junction reports as irregular) rather than a regular file.
func checkNotLink(path string) error {
	fi, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	if fi.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 || !fi.Mode().IsRegular() {
		return fmt.Errorf("lock file %s is a symlink or not a regular file", filepath.Base(path))
	}
	return nil
}
