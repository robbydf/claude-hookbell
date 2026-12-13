package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/robbydf/claude-hookbell/internal/install"
)

// copilotEnv points COPILOT_HOME and CLAUDE_CONFIG_DIR at temp dirs.
func copilotEnv(t *testing.T) (copilotHome, claudeDir string) {
	t.Helper()
	copilotHome, claudeDir = t.TempDir(), t.TempDir()
	t.Setenv("COPILOT_HOME", copilotHome)
	t.Setenv("CLAUDE_CONFIG_DIR", claudeDir)
	return copilotHome, claudeDir
}

func fakeCopilotPlugin(t *testing.T, home string) {
	t.Helper()
	dir := filepath.Join(home, "installed-plugins", "hookbell")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "plugin.json"), []byte(`{"name":"hookbell"}`), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestInstallHostCopilot(t *testing.T) {
	home, claudeDir := copilotEnv(t)
	var out, errb bytes.Buffer
	if code := runInstall([]string{"--host", "copilot"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	path := filepath.Join(home, "hooks", "hookbell.json")
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	want, _ := install.RenderCopilot("hookbell")
	if !bytes.Equal(got, want) {
		t.Errorf("hook file differs from RenderCopilot")
	}
	if _, err := os.Stat(filepath.Join(claudeDir, "settings.json")); err == nil {
		t.Error("Claude settings file was created")
	}

	hb := fakeExe(t, "hookbell")
	out.Reset()
	if code := runInstall([]string{"--host", "copilot", "--binary", hb}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	got, _ = os.ReadFile(path)
	want, _ = install.RenderCopilot(hb)
	if !bytes.Equal(got, want) || !strings.Contains(string(got), `"exec"`) {
		t.Errorf("not exec form for %s:\n%s", hb, got)
	}
}

func TestInstallHostCopilotRejectsSettings(t *testing.T) {
	copilotEnv(t)
	for name, f := range map[string]func([]string, *bytes.Buffer, *bytes.Buffer) int{
		"install":   func(a []string, o, e *bytes.Buffer) int { return runInstall(a, o, e) },
		"uninstall": func(a []string, o, e *bytes.Buffer) int { return runUninstall(a, o, e) },
	} {
		var out, errb bytes.Buffer
		if code := f([]string{"--host", "copilot", "--settings", "x"}, &out, &errb); code != 2 {
			t.Errorf("%s: exit %d", name, code)
		}
		if !strings.Contains(errb.String(), "--settings") {
			t.Errorf("%s: stderr %q", name, errb.String())
		}
	}
}

func TestInstallUnknownHost(t *testing.T) {
	copilotEnv(t)
	var out, errI, errU bytes.Buffer
	if code := runInstall([]string{"--host", "opencode"}, &out, &errI); code != 2 {
		t.Errorf("install: exit %d", code)
	}
	if code := runUninstall([]string{"--host", "opencode"}, &out, &errU); code != 2 {
		t.Errorf("uninstall: exit %d", code)
	}
	if !strings.Contains(errI.String(), `install: unknown --host "opencode"`) {
		t.Errorf("install stderr %q", errI.String())
	}
	if !strings.Contains(errU.String(), `uninstall: unknown --host "opencode"`) {
		t.Errorf("uninstall stderr %q", errU.String())
	}
}

func TestInstallHostCopilotWarnsPlugin(t *testing.T) {
	home, _ := copilotEnv(t)
	fakeCopilotPlugin(t, home)
	var out, errb bytes.Buffer
	if code := runInstall([]string{"--host", "copilot"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	if !strings.Contains(out.String(), "the hookbell Copilot plugin is also installed") {
		t.Errorf("stdout %q", out.String())
	}
}

func TestUninstallHostCopilot(t *testing.T) {
	home, _ := copilotEnv(t)
	var out, errb bytes.Buffer
	if code := runInstall([]string{"--host", "copilot"}, &out, &errb); code != 0 {
		t.Fatalf("install exit %d: %s", code, errb.String())
	}
	if code := runUninstall([]string{"--host", "copilot"}, &out, &errb); code != 0 {
		t.Fatalf("uninstall exit %d: %s", code, errb.String())
	}
	if _, err := os.Stat(filepath.Join(home, "hooks", "hookbell.json")); err == nil {
		t.Error("hook file still exists")
	}
}

func TestDoctorCopilotRelativeHome(t *testing.T) {
	t.Setenv("COPILOT_HOME", filepath.Join("rel", "dir"))
	var buf bytes.Buffer
	doctorCopilot(&report{w: &buf})
	if out := buf.String(); !strings.Contains(out, "! copilot: ") || !strings.Contains(out, "COPILOT_HOME") {
		t.Errorf("want a COPILOT_HOME warning, got %q", out)
	}
}

func TestDoctorCopilot(t *testing.T) {
	render := func(t *testing.T, home, bin string) {
		t.Helper()
		data, err := install.RenderCopilot(bin)
		if err != nil {
			t.Fatal(err)
		}
		writeCopilotFile(t, home, data)
	}
	tests := []struct {
		name   string
		setup  func(t *testing.T, home string)
		want   []string
		silent bool
	}{
		{name: "home absent", silent: true},
		{name: "current", setup: func(t *testing.T, h string) { render(t, h, "hookbell") },
			want: []string{"✓ copilot: hooks installed (", "HOME_HOOKS_PATH"}},
		{name: "stale", setup: func(t *testing.T, h string) {
			writeCopilotFile(t, h, []byte(`{"version":1,"hooks":{"Stop":[{"type":"command","command":"hookbell hook --host copilot finished","timeoutSec":10}]}}`))
		}, want: []string{"! copilot: ", "out of date", "hookbell install --host copilot"}},
		{name: "foreign", setup: func(t *testing.T, h string) { writeCopilotFile(t, h, []byte(`{"mine":true}`)) },
			want: []string{"! copilot: ", "not a hookbell hook file"}},
		{name: "plugin only", setup: func(t *testing.T, h string) { fakeCopilotPlugin(t, h) },
			want: []string{"✓ copilot: hooks provided by the hookbell plugin"}},
		{name: "missing", setup: func(t *testing.T, h string) {},
			want: []string{"! copilot: no hookbell hooks found"}},
		{name: "both", setup: func(t *testing.T, h string) { render(t, h, "hookbell"); fakeCopilotPlugin(t, h) },
			want: []string{"! copilot: both the hook file and the hookbell plugin are active"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			home := filepath.Join(t.TempDir(), ".copilot")
			t.Setenv("COPILOT_HOME", home)
			if tt.setup != nil {
				if err := os.MkdirAll(home, 0o755); err != nil {
					t.Fatal(err)
				}
				tt.setup(t, home)
			}
			var buf bytes.Buffer
			doctorCopilot(&report{w: &buf})
			out := buf.String()
			if tt.silent {
				if strings.Contains(out, "copilot:") {
					t.Errorf("expected no copilot line, got %q", out)
				}
				return
			}
			if strings.Count(out, "\n") != 1 {
				t.Errorf("want exactly one line, got %q", out)
			}
			for _, w := range tt.want {
				w = strings.ReplaceAll(w, "HOME_HOOKS_PATH", filepath.Join(home, "hooks", "hookbell.json"))
				if !strings.Contains(out, w) {
					t.Errorf("output %q lacks %q", out, w)
				}
			}
		})
	}
}

func writeCopilotFile(t *testing.T, home string, data []byte) {
	t.Helper()
	p := filepath.Join(home, "hooks", "hookbell.json")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestCopilotDryRun(t *testing.T) {
	home, _ := copilotEnv(t)
	path := filepath.Join(home, "hooks", "hookbell.json")
	var out, errb bytes.Buffer
	if code := runInstall([]string{"--host", "copilot", "--dry-run"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	if _, err := os.Stat(path); err == nil {
		t.Error("dry-run install wrote the file")
	}
	if !strings.Contains(out.String(), `"version": 1`) {
		t.Errorf("dry-run did not print content: %q", out.String())
	}
	if code := runInstall([]string{"--host", "copilot"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	out.Reset()
	if code := runUninstall([]string{"--host", "copilot", "--dry-run"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	if _, err := os.Stat(path); err != nil {
		t.Error("dry-run uninstall removed the file")
	}
	if !strings.Contains(out.String(), "removing") {
		t.Errorf("stdout %q", out.String())
	}
}

func TestCopilotForeignFile(t *testing.T) {
	home, _ := copilotEnv(t)
	foreign := []byte(`{"mine":true}`)
	writeCopilotFile(t, home, foreign)
	path := filepath.Join(home, "hooks", "hookbell.json")
	var out, errb bytes.Buffer
	if code := runInstall([]string{"--host", "copilot"}, &out, &errb); code != 1 {
		t.Errorf("install exit %d", code)
	}
	if code := runUninstall([]string{"--host", "copilot"}, &out, &errb); code != 1 {
		t.Errorf("uninstall exit %d", code)
	}
	got, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(got, foreign) {
		t.Errorf("foreign file changed: %q %v", got, err)
	}
}
