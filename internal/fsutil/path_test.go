package fsutil

import (
	"errors"
	"path/filepath"
	"runtime"
	"testing"
)

func home(h string) func() (string, error) { return func() (string, error) { return h, nil } }

func TestExpandPathWindowsRules(t *testing.T) {
	for _, p := range []string{`C:ca.pem`, `c:`} {
		if _, err := expandPath(p, `C:\cfg`, "windows", home(`C:\h`)); err == nil {
			t.Errorf("%q: drive-relative accepted", p)
		}
	}
	rooted := map[string]string{}
	if runtime.GOOS == "windows" { // VolumeName is OS-specific
		rooted[`\certs\ca.pem`] = `C:\certs\ca.pem`
		rooted[`/certs/ca.pem`] = `C:/certs/ca.pem`
	}
	for p, want := range rooted {
		if got, err := expandPath(p, `C:\cfg`, "windows", home("")); err != nil || got != want {
			t.Errorf("%q: got %q %v, want %q", p, got, err, want)
		}
	}
	for p, want := range map[string]string{
		`D:\x.pem`:       `D:\x.pem`,
		`D:/x.pem`:       `D:/x.pem`,
		`\\srv\sh\x.pem`: `\\srv\sh\x.pem`,
	} {
		if got, err := expandPath(p, `C:\cfg`, "windows", home("")); err != nil || got != want {
			t.Errorf("%q: got %q %v, want %q", p, got, err, want)
		}
	}
}

func TestExpandPathGeneric(t *testing.T) {
	h := filepath.Join(string(filepath.Separator), "h")
	base := filepath.Join(string(filepath.Separator), "base")
	for p, want := range map[string]string{
		"~":         h,
		"~/a/b.pem": filepath.Join(h, "a", "b.pem"),
		`~\a\b.pem`: filepath.Join(h, "a", "b.pem"),
		"rel/x.pem": filepath.Join(base, "rel", "x.pem"),
		"":          "",
	} {
		if got, err := expandPath(p, base, "linux", home(h)); err != nil || got != want {
			t.Errorf("%q: got %q %v, want %q", p, got, err, want)
		}
	}
	// Slash-rooted is absolute under the simulated Unix rules on every host OS.
	if got, _ := expandPath("/abs/x", base, "linux", home(h)); got != "/abs/x" {
		t.Errorf("abs: %q", got)
	}
	if got, _ := expandPath("C:ca.pem", base, "linux", home(h)); got != filepath.Join(base, "C:ca.pem") {
		t.Errorf("linux drive-like: %q", got)
	}
	if got, _ := expandPath("rel", "", "linux", home(h)); got != "rel" {
		t.Errorf("no base: %q", got)
	}
	if _, err := expandPath("~/x", base, "linux", func() (string, error) { return "", errors.New("no home") }); err == nil {
		t.Error("missing home accepted")
	}
}

func TestExpandCwdDriveRelativeUsesAbs(t *testing.T) {
	getwd := func() (string, error) { return `C:\proj`, nil }
	abs := func(p string) (string, error) { return `C:\drivecwd\` + p[2:], nil }
	got := expandCwd(`C:hb`, "windows", getwd, home(`C:\h`), abs)
	if got != `C:\drivecwd\hb` {
		t.Fatalf("got %q", got)
	}
	// Already absolute: abs must not be consulted.
	noabs := func(string) (string, error) { t.Fatal("abs called"); return "", nil }
	if got := expandCwd(`D:\x`, "windows", getwd, home(`C:\h`), noabs); got != `D:\x` {
		t.Fatalf("got %q", got)
	}
	if got := expandCwd(`/a/b`, "linux", func() (string, error) { return "/c", nil }, home("/h"), noabs); got != "/a/b" {
		t.Fatalf("got %q", got)
	}
}

func TestExpandCwdWindowsRuntime(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("windows only")
	}
	d := t.TempDir()
	got := ExpandCwd(filepath.VolumeName(d) + "hbdrive")
	if !filepath.IsAbs(got) {
		t.Fatalf("not absolute: %q", got)
	}
}
