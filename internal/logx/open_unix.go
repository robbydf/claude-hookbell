//go:build unix

package logx

import (
	"fmt"
	"os"
	"syscall"
)

// openLog opens the log for appending without following a symlink at path.
func openLog(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY|syscall.O_NOFOLLOW, 0o600)
}

// tightenDir requires dir to be a real directory owned by the current user
// and removes group/other permission bits.
func tightenDir(dir string) error {
	fi, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !fi.IsDir() || fi.Mode()&os.ModeSymlink != 0 || !ok || int(st.Uid) != os.Getuid() {
		return fmt.Errorf("log directory is not a real directory owned by the current user")
	}
	if fi.Mode().Perm()&0o077 == 0 {
		return nil
	}
	d, err := os.OpenFile(dir, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	return d.Chmod(0o700)
}
