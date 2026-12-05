//go:build !unix

package state

import (
	"os"

	"github.com/gofrs/flock"
)

func newLock(path string) *flock.Flock { return flock.New(path) }

// CheckTrusted creates the state directory. On Windows the per-user cache
// directory is protected by the profile's ACLs and there is no uid or mode to
// verify, so no further checks are made.
func (s *Store) CheckTrusted() error { return os.MkdirAll(s.dir, 0o700) }
