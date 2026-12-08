package fsutil

import (
	"errors"
	"path/filepath"
	"runtime"
	"testing"
)

func TestInProject(t *testing.T) {
	home := t.TempDir()
	proj := filepath.Join(home, "src", "repo")
	other := filepath.Join(home, ".cache", "hookbell")
	fixed := func(s string) func() (string, error) { return func() (string, error) { return s, nil } }
	failing := func() (string, error) { return "", errors.New("no") }
	goos := runtime.GOOS

	cases := []struct {
		name, path, projectDir string
		cwd                    func() (string, error)
		want                   bool
	}{
		{"empty", "", proj, fixed(proj), false},
		{"inside project dir", filepath.Join(proj, "ca.pem"), proj, failing, true},
		{"project dir itself", proj, proj, failing, true},
		{"sibling with prefix name", proj + "-evil/ca.pem", proj, failing, false},
		{"inside cwd", filepath.Join(proj, "x", "ca.pem"), "", fixed(proj), true},
		{"outside cwd", filepath.Join(other, "ca.pem"), "", fixed(proj), false},
		{"cwd is home", filepath.Join(other, "ca.pem"), "", fixed(home), false},
		{"cwd above home", filepath.Join(other, "ca.pem"), "", fixed(filepath.Dir(home)), false},
		{"relative resolves against real cwd", "", "", fixed(proj), false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := inProject(c.path, c.projectDir, c.cwd, fixed(home), goos); got != c.want {
				t.Fatalf("inProject(%q) = %v, want %v", c.path, got, c.want)
			}
		})
	}
}
