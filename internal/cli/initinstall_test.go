package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/robbydf/claude-hookbell/internal/install"
	"github.com/robbydf/claude-hookbell/internal/secrets"
)

// fakeExe returns the path of a fake executable. The path is symlink-resolved
// because chooseHookBinary reports the resolved running executable (on macOS
// t.TempDir() sits under /var, a symlink to /private/var).
func fakeExe(t *testing.T, name string) string {
	t.Helper()
	dir := t.TempDir()
	if r, err := filepath.EvalSymlinks(dir); err == nil {
		dir = r
	}
	p := filepath.Join(dir, "tools dir", name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func noPath(string) (string, error)   { return "", errors.New("not found") }
func onPath(s string) (string, error) { return s, nil }

func TestChooseHookBinary(t *testing.T) {
	exe := fakeExe(t, "hookbell")
	exeFn := func() (string, error) { return exe, nil }

	args, _, skip, _ := chooseHookBinary(nil, onPath, exeFn)
	if skip || args != nil {
		t.Errorf("PATH: args=%v skip=%v", args, skip)
	}
	args, _, skip, _ = chooseHookBinary(nil, noPath, exeFn)
	if skip || len(args) != 2 || args[0] != "--binary" || filepath.Base(args[1]) != "hookbell" {
		t.Errorf("no PATH: args=%v skip=%v", args, skip)
	}
	// existing explicit binary wins even when PATH has hookbell
	mkDoc := func(cmd string) []byte {
		b, _ := json.Marshal(cmd)
		return []byte(`{"hooks":{"Stop":[{"hooks":[{"type":"command","command":` + string(b) + `,"args":["hook","finished"]}]}]}}`)
	}
	old := fakeExe(t, "hookbell")
	args, desc, skip, _ := chooseHookBinary(mkDoc(old), onPath, exeFn)
	if skip || len(args) != 2 || args[1] != old || desc != old {
		t.Errorf("existing: args=%v desc=%q", args, desc)
	}
	// missing explicit path falls through to PATH, with a note
	gone := filepath.Join(t.TempDir(), "gone", "hookbell")
	args, _, skip, note := chooseHookBinary(mkDoc(gone), onPath, exeFn)
	if skip || args != nil || !strings.Contains(note, "does not exist") {
		t.Errorf("missing->PATH: args=%v skip=%v note=%q", args, skip, note)
	}
	// ... and to the running executable without PATH
	args, _, skip, note = chooseHookBinary(mkDoc(gone), noPath, exeFn)
	if skip || len(args) != 2 || args[1] != exe || !strings.Contains(note, "does not exist") {
		t.Errorf("missing->exe: args=%v skip=%v note=%q", args, skip, note)
	}
	// a directory is not a binary either
	dirBin := filepath.Join(t.TempDir(), "hookbell")
	if err := os.Mkdir(dirBin, 0o755); err != nil {
		t.Fatal(err)
	}
	args, _, _, note = chooseHookBinary(mkDoc(dirBin), onPath, exeFn)
	if args != nil || note == "" {
		t.Errorf("dir: args=%v note=%q", args, note)
	}
	// renamed binary, no PATH: skipped with a message
	bad := fakeExe(t, "other")
	_, _, skip, note = chooseHookBinary(nil, noPath, func() (string, error) { return bad, nil })
	if !skip || !strings.Contains(note, "hookbell") {
		t.Errorf("renamed: skip=%v note=%q", skip, note)
	}
}

func initInstallRun(t *testing.T) (settings, out string) {
	t.Helper()
	setup(t, "")
	dir := t.TempDir()
	t.Setenv("HOOKBELL_CONFIG", filepath.Join(dir, "config.toml"))
	t.Setenv("HOOKBELL_SLACK_BOT_TOKEN", "")
	t.Setenv("HOOKBELL_TELEGRAM_BOT_TOKEN", "")
	cc := filepath.Join(dir, "claude")
	t.Setenv("CLAUDE_CONFIG_DIR", cc)
	settings = filepath.Join(cc, "settings.json")
	be := &fakeBackend{}
	secretStore = func() *secrets.Store { return secrets.NewWith(be, func(string) string { return "" }) }
	telegramDiscoverTimeout = 5 * time.Second
	return settings, dir
}

func runInitInstall(t *testing.T) string {
	t.Helper()
	script := strings.Join([]string{"both", "bot", "xoxb-wizard-token-9999", "dm", "U123", "n",
		"123456:WIZARDtokenABCdef", "y", "full", "", "y", "n"}, "\n") + "\n"
	var out bytes.Buffer
	if code := Run([]string{"init"}, strings.NewReader(script), &out, &out); code != 0 {
		t.Fatalf("code %d\n%s", code, out.String())
	}
	return out.String()
}

func withInjected(t *testing.T, l func(string) (string, error), e func() (string, error)) {
	oldL, oldE := lookPathFn, executableFn
	lookPathFn, executableFn = l, e
	t.Cleanup(func() { lookPathFn, executableFn = oldL, oldE })
}

func TestInitInstallKeepsExecForm(t *testing.T) {
	settings, _ := initInstallRun(t)
	hb := fakeExe(t, "hookbell")
	var sink bytes.Buffer
	if code := runInstall([]string{"--binary", hb, "--settings", settings}, &sink, &sink); code != 0 {
		t.Fatal(sink.String())
	}
	withInjected(t, noPath, func() (string, error) { return hb, nil })
	runInitInstall(t)
	data, _ := os.ReadFile(settings)
	if n := strings.Count(string(data), `"args"`); n != len(install.Entries("hookbell")) {
		t.Errorf("exec-form handlers = %d\n%s", n, data)
	}
	if strings.Contains(string(data), `"hookbell hook`) {
		t.Errorf("bare form written:\n%s", data)
	}
}

func TestInitInstallNoPathUsesExecutable(t *testing.T) {
	settings, _ := initInstallRun(t)
	hb := fakeExe(t, "hookbell")
	withInjected(t, noPath, func() (string, error) { return hb, nil })
	out := runInitInstall(t)
	data, _ := os.ReadFile(settings)
	if n := strings.Count(string(data), `"args"`); n != len(install.Entries("hookbell")) {
		t.Errorf("exec-form handlers = %d\n%s", n, data)
	}
	if !strings.Contains(out, "Installing hooks that run:") {
		t.Errorf("binary not announced:\n%s", out)
	}
}

func TestInitInstallPathUsesBare(t *testing.T) {
	settings, _ := initInstallRun(t)
	withInjected(t, onPath, func() (string, error) { return "", errors.New("unused") })
	runInitInstall(t)
	data, _ := os.ReadFile(settings)
	if strings.Contains(string(data), `"args"`) || !strings.Contains(string(data), install.Command("finished")) {
		t.Errorf("want bare form:\n%s", data)
	}
}

func TestInstallExpandsSettingsAndBinary(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	hbDir := filepath.Join(home, "bin")
	if err := os.MkdirAll(hbDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hbDir, "hookbell"), []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hbDir, "hookbell.exe"), []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	cwd := t.TempDir()
	t.Chdir(cwd)
	var out bytes.Buffer
	if code := runInstall([]string{"--settings", `~/c/settings.json`, "--binary", `~\bin\hookbell`}, &out, &out); code != 0 {
		t.Fatal(out.String())
	}
	if _, err := os.Stat(filepath.Join(home, "c", "settings.json")); err != nil {
		t.Errorf("settings not under home: %v\n%s", err, out.String())
	}
	if _, err := os.Stat(filepath.Join(cwd, "~")); err == nil {
		t.Error("literal ~ directory created in cwd")
	}
	out.Reset()
	if code := runUninstall([]string{"--settings", `~/c/settings.json`}, &out, &out); code != 0 {
		t.Fatal(out.String())
	}
}
