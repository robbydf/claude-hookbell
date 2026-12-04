package fsutil

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// ExpandCwd normalises a path-valued environment variable or setting the way
// every process must: ~ expanded, relative values anchored to the current
// working directory. On Windows a drive-relative value (C:x) is resolved with
// filepath.Abs against that drive's working directory. A value that still
// cannot be resolved (no home or cwd) is returned unchanged.
func ExpandCwd(p string) string {
	return expandCwd(p, runtime.GOOS, os.Getwd, os.UserHomeDir, filepath.Abs)
}

func expandCwd(p, goos string, getwd, userHome func() (string, error), abs func(string) (string, error)) string {
	cwd, err := getwd()
	if err != nil {
		cwd = ""
	}
	out, err := expandPath(p, cwd, goos, userHome)
	if err != nil {
		out = p
	}
	if out != "" && !isAbs(out, goos) {
		if a, aerr := abs(out); aerr == nil {
			return a
		}
	}
	return out
}

// isAbs reports whether p is absolute under goos's rules.
func isAbs(p, goos string) bool {
	if goos == "windows" {
		if strings.HasPrefix(p, `\\`) || strings.HasPrefix(p, "//") {
			return true
		}
		return len(p) >= 3 && p[1] == ':' && (p[2] == '\\' || p[2] == '/')
	}
	return p[0] == '/'
}

// ExpandPath is the single path-normalisation rule for user-supplied file
// paths: a leading ~, ~/ or ~\ (accepted on every OS) becomes the home
// directory; a path that is still relative is joined to baseDir (when baseDir
// is not empty). On Windows a rooted path without a drive (\x) takes baseDir's
// volume, UNC paths are kept, and a drive-relative path (C:x) is an error
// because it depends on a per-drive working directory. Empty input and input
// with control characters are returned unchanged.
func ExpandPath(p, baseDir string) (string, error) {
	return expandPath(p, baseDir, runtime.GOOS, os.UserHomeDir)
}

func expandPath(p, baseDir, goos string, userHome func() (string, error)) (string, error) {
	if p == "" || strings.ContainsFunc(p, func(r rune) bool { return r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) }) {
		return p, nil
	}
	if p == "~" || strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		home, err := userHome()
		if err != nil {
			return "", err
		}
		rest := strings.TrimLeft(p[1:], `/\`)
		if rest == "" {
			return home, nil
		}
		return filepath.Join(home, strings.ReplaceAll(rest, `\`, "/")), nil
	}
	if goos == "windows" {
		if len(p) >= 2 && p[1] == ':' && (p[0]|0x20 >= 'a' && p[0]|0x20 <= 'z') {
			if len(p) == 2 || (p[2] != '\\' && p[2] != '/') {
				return "", errors.New(`drive-relative path; use a full path like C:\certs\ca.pem or a path relative to the config file`)
			}
			return p, nil
		}
		if strings.HasPrefix(p, `\\`) || strings.HasPrefix(p, "//") {
			return p, nil
		}
		if p[0] == '\\' || p[0] == '/' {
			if baseDir == "" {
				return p, nil
			}
			return filepath.VolumeName(baseDir) + p, nil
		}
	} else if p[0] == '/' { // slash-rooted is absolute by Unix rules, whatever the host OS
		return p, nil
	}
	if baseDir == "" {
		return p, nil
	}
	return filepath.Join(baseDir, p), nil
}
