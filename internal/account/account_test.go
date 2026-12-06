package account

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func write(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), ".claude.json")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestReadFile(t *testing.T) {
	p := write(t, `{"projects":{"x":{}},"oauthAccount":{"emailAddress":"a@b.co","organizationUuid":"org-1","other":1}}`)
	got := ReadFile(p)
	if got.Email != "a@b.co" || got.OrgID != "org-1" {
		t.Fatalf("got %+v", got)
	}
}

func TestReadFileDegradesToEmpty(t *testing.T) {
	for name, p := range map[string]string{
		"missing":      filepath.Join(t.TempDir(), "nope.json"),
		"empty path":   "",
		"not json":     write(t, "{{{"),
		"no account":   write(t, `{"projects":{}}`),
		"wrong shape":  write(t, `{"oauthAccount":"x"}`),
		"api key user": write(t, `{"oauthAccount":null}`),
	} {
		if got := ReadFile(p); got != (Info{}) {
			t.Errorf("%s: got %+v, want empty", name, got)
		}
	}
}

func TestLabel(t *testing.T) {
	i := Info{Email: "a@b.co", OrgID: "org-1"}
	for mode, want := range map[string]string{"email": "a@b.co", "org": "org-1", "off": "", "": "", "bogus": ""} {
		if got := i.Label(mode); got != want {
			t.Errorf("Label(%q)=%q want %q", mode, got, want)
		}
	}
	if got := (Info{OrgID: "org-1"}).Label("email"); got != "" {
		t.Errorf("email mode must not fall back to org, got %q", got)
	}
}

func TestPathHonoursConfigDir(t *testing.T) {
	d := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", d)
	if got, want := Path(), filepath.Join(d, ".claude.json"); got != want {
		t.Errorf("Path()=%q want %q", got, want)
	}
}

func TestPathFallsBackToHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	if got, want := Path(), filepath.Join(home, ".claude.json"); got != want {
		t.Errorf("Path()=%q want %q", got, want)
	}
}

func TestForReadsOnlyWhenAsked(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".claude.json"), []byte(`{"oauthAccount":{"emailAddress":"a@b.co","organizationUuid":"org-1"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	for mode, want := range map[string]string{"email": "a@b.co", "org": "org-1", "off": "", "": "", "x": ""} {
		if got := For(mode); got != want {
			t.Errorf("For(%q)=%q want %q", mode, got, want)
		}
	}
}

func TestReadFileSkipsLargeUnrelatedData(t *testing.T) {
	big := `{"projects":{"a":[` + strings.Repeat(`{"k":"v","n":[1,2,3]},`, 50000) + `{}]},"oauthAccount":{"emailAddress":"a@b.co"},"tail":1}`
	if got := ReadFile(write(t, big)); got.Email != "a@b.co" {
		t.Errorf("got %+v", got)
	}
}
