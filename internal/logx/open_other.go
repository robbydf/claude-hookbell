//go:build !unix

package logx

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
)

// openLog opens the log for appending. There is no O_NOFOLLOW here, so path
// is checked with Lstat first (a small race remains).
func openLog(path string) (*os.File, error) {
	fi, err := os.Lstat(path)
	if err == nil && (fi.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 || !fi.Mode().IsRegular()) {
		return nil, fmt.Errorf("log file is a symlink or not a regular file")
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	return os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
}

// tightenDir only requires a real directory: permissions follow the profile
// directory's ACLs.
func tightenDir(dir string) error {
	fi, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if fi.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 || !fi.IsDir() {
		return fmt.Errorf("log directory is not a real directory")
	}
	return nil
}
