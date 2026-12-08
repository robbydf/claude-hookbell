package fsutil

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// InProject reports whether path lies inside the project Claude Code is
// running the hook in: $CLAUDE_PROJECT_DIR when set, and the current working
// directory unless that is the home directory or one of its ancestors (so a
// command run from ~ does not treat the whole home as "the project").
//
// A repository's .claude/settings.json can set environment variables for hook
// processes, so a security-relevant path (a CA bundle, the config file, the
// state directory) that points into the project is treated as untrusted.
// Symlinks are resolved where the path exists.
func InProject(path string) bool {
	return inProject(path, os.Getenv("CLAUDE_PROJECT_DIR"), os.Getwd, os.UserHomeDir, runtime.GOOS)
}

func inProject(path, projectDir string, getwd, userHome func() (string, error), goos string) bool {
	if path == "" {
		return false
	}
	p := canonical(path)
	if projectDir != "" && within(p, canonical(projectDir), goos) {
		return true
	}
	cwd, err := getwd()
	if err != nil || cwd == "" {
		return false
	}
	c := canonical(cwd)
	if home, err := userHome(); err == nil && home != "" && within(canonical(home), c, goos) {
		return false // cwd is ~ or above it
	}
	return within(p, c, goos)
}

// canonical returns an absolute, cleaned path with symlinks resolved for the
// longest existing prefix.
func canonical(p string) string {
	if a, err := filepath.Abs(p); err == nil {
		p = a
	}
	p = filepath.Clean(p)
	rest := ""
	for cur := p; ; {
		if r, err := filepath.EvalSymlinks(cur); err == nil {
			if rest == "" {
				return r
			}
			return filepath.Join(r, rest)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return p
		}
		rest = filepath.Join(filepath.Base(cur), rest)
		cur = parent
	}
}

// within reports whether p equals dir or lies below it.
func within(p, dir, goos string) bool {
	if goos == "windows" || goos == "darwin" {
		p, dir = strings.ToLower(p), strings.ToLower(dir)
	}
	if p == dir {
		return true
	}
	sep := string(filepath.Separator)
	return strings.HasPrefix(p, strings.TrimSuffix(dir, sep)+sep)
}
