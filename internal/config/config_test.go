package config

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func envMap(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func TestMissingFileGivesDefaults(t *testing.T) {
	cfg, err := LoadFrom(filepath.Join(t.TempDir(), "nope.toml"), envMap(nil))
	if err != nil {
		t.Fatal(err)
	}
	if cfg != Defaults() {
		t.Errorf("got %+v", cfg)
	}
	if cfg.Noise.RateLimit != (RateLimit{10, 5 * time.Minute}) {
		t.Errorf("rate limit %v", cfg.Noise.RateLimit)
	}
}

const sample = `
[general]
content_level = "full"
http_timeout = "5s"
[events]
idle = false
[noise]
min_task_duration = "45s"
rate_limit = "3/1m"
only_when_away = false
[channels.slack]
enabled = true
mode = "webhook"
[channels.telegram]
enabled = true
chat_id = "42"
content_level = "minimal"
`

func TestFileOverridesDefaults(t *testing.T) {
	p := filepath.Join(t.TempDir(), "c.toml")
	if err := os.WriteFile(p, []byte(sample), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadFrom(p, envMap(nil))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.General.ContentLevel != "full" || cfg.General.HTTPTimeout.D() != 5*time.Second {
		t.Errorf("general %+v", cfg.General)
	}
	if cfg.Events.Idle || !cfg.Events.Permission {
		t.Errorf("events %+v", cfg.Events)
	}
	if cfg.Noise.MinTaskDuration.D() != 45*time.Second || cfg.Noise.DedupeWindow.D() != time.Minute ||
		cfg.Noise.RateLimit != (RateLimit{3, time.Minute}) || cfg.Noise.OnlyWhenAway {
		t.Errorf("noise %+v", cfg.Noise)
	}
	if cfg.LevelFor("telegram") != "minimal" || cfg.LevelFor("slack") != "full" {
		t.Error("LevelFor wrong")
	}
	if !cfg.Events.Enabled("plan") || cfg.Events.Enabled("idle") || cfg.Events.Enabled("bogus") {
		t.Error("Enabled wrong")
	}
}

func TestEnvOverridesFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "c.toml")
	_ = os.WriteFile(p, []byte(sample), 0o600)
	cfg, err := LoadFrom(p, envMap(map[string]string{
		"HOOKBELL_CONTENT_LEVEL":    "minimal",
		"HOOKBELL_EVENTS_IDLE":      "true",
		"HOOKBELL_RATE_LIMIT":       "7/10m",
		"HOOKBELL_ONLY_WHEN_AWAY":   "true",
		"HOOKBELL_SLACK_MODE":       "bot",
		"HOOKBELL_SLACK_CHANNEL":    "D1",
		"HOOKBELL_TELEGRAM_ENABLED": "false",
		"HOOKBELL_HTTP_TIMEOUT":     "1s",
		"HOOKBELL_DEDUPE_WINDOW":    "2m",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.General.ContentLevel != "minimal" || !cfg.Events.Idle || cfg.Noise.RateLimit != (RateLimit{7, 10 * time.Minute}) ||
		!cfg.Noise.OnlyWhenAway || cfg.Channels.Slack.Mode != "bot" || cfg.Channels.Slack.Channel != "D1" ||
		cfg.Channels.Telegram.Enabled || cfg.General.HTTPTimeout.D() != time.Second || cfg.Noise.DedupeWindow.D() != 2*time.Minute {
		t.Errorf("got %+v", cfg)
	}
	if cfg.LevelFor("slack") != "minimal" {
		t.Error("slack should inherit general")
	}
}

func TestInvalid(t *testing.T) {
	for name, env := range map[string]map[string]string{
		"level":    {"HOOKBELL_CONTENT_LEVEL": "loud"},
		"bool":     {"HOOKBELL_SLACK_ENABLED": "maybe"},
		"duration": {"HOOKBELL_DEDUPE_WINDOW": "soon"},
		"rate":     {"HOOKBELL_RATE_LIMIT": "10"},
		"mode":     {"HOOKBELL_SLACK_MODE": "carrier-pigeon"},
	} {
		if _, err := LoadFrom(filepath.Join(t.TempDir(), "x"), envMap(env)); err == nil {
			t.Errorf("%s: want error", name)
		}
	}
	p := filepath.Join(t.TempDir(), "bad.toml")
	_ = os.WriteFile(p, []byte("[noise]\nrate_limit = \"x/y\""), 0o600)
	if _, err := LoadFrom(p, envMap(nil)); err == nil {
		t.Error("bad file: want error")
	}
}

func TestWriteRoundTrip(t *testing.T) {
	p := filepath.Join(t.TempDir(), "sub", "dir", "config.toml")
	want := Defaults()
	want.Channels.Telegram = Telegram{Enabled: true, ChatID: "99", ContentLevel: "minimal"}
	if err := Write(p, want); err != nil {
		t.Fatal(err)
	}
	if st, _ := os.Stat(p); runtime.GOOS != "windows" && st.Mode().Perm()&0o077 != 0 {
		t.Errorf("mode %v", st.Mode())
	}
	got, err := LoadFrom(p, envMap(nil))
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Errorf("got %+v\nwant %+v", got, want)
	}
}

func TestPathEnv(t *testing.T) {
	want := filepath.Join(t.TempDir(), "y.toml")
	t.Setenv("HOOKBELL_CONFIG", want)
	if Path() != want {
		t.Error(Path())
	}
}

func TestCABundlePrecedence(t *testing.T) {
	path := filepath.Join(t.TempDir(), "c.toml")
	fileCA := filepath.Join(t.TempDir(), "file.pem")
	if err := os.WriteFile(path, []byte("[general]\nca_bundle = '"+fileCA+"'\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	envCA := filepath.Join(t.TempDir(), "env", "ca.pem")
	cfg, err := LoadFrom(path, envMap(nil))
	if err != nil || cfg.General.CABundle != fileCA {
		t.Fatalf("file: %q %v", cfg.General.CABundle, err)
	}
	cfg, err = LoadFrom(path, envMap(map[string]string{"HOOKBELL_CA_BUNDLE": envCA}))
	if err != nil || cfg.General.CABundle != envCA {
		t.Fatalf("env: %q %v", cfg.General.CABundle, err)
	}
	cfg, err = LoadFrom(filepath.Join(t.TempDir(), "none.toml"), envMap(nil))
	if err != nil || cfg.General.CABundle != "" {
		t.Fatalf("default: %q %v", cfg.General.CABundle, err)
	}
}

func TestLevelsCaseInsensitiveAndLenient(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "c.toml")
	if err := os.WriteFile(p, []byte("[general]\ncontent_level = \" Full \"\n[channels.slack]\ncontent_level = \"SUMMARY\"\nmode = \"Bot\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadFrom(p, func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	if cfg.LevelFor("slack") != "summary" || cfg.LevelFor("telegram") != "full" {
		t.Errorf("levels: %q %q", cfg.LevelFor("slack"), cfg.LevelFor("telegram"))
	}
	hand := Defaults()
	hand.General.ContentLevel = "FULL"
	if hand.Validate() != nil || hand.LevelFor("slack") != "full" {
		t.Error("hand-built config not tolerant")
	}
	bad := Defaults()
	bad.General.ContentLevel = "bogus"
	if bad.Validate() == nil {
		t.Error("bogus level accepted")
	}
	t.Setenv("HOOKBELL_CONFIG", p)
	t.Setenv("HOOKBELL_TELEGRAM_CONTENT_LEVEL", "bogus")
	if _, err := Load(); err == nil {
		t.Error("strict Load should fail on invalid level")
	}
	cfg, warns, err := LoadLenient()
	if err != nil || len(warns) != 1 || cfg.LevelFor("telegram") != "minimal" {
		t.Errorf("lenient: %v %v %q", err, warns, cfg.LevelFor("telegram"))
	}
}

func TestChatIDIntOrString(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{`chat_id = 123456789`, "123456789"},
		{`chat_id = -1001234567890`, "-1001234567890"},
		{`chat_id = "-1001234567890"`, "-1001234567890"},
		{`chat_id = "@chan"`, "@chan"},
	} {
		p := filepath.Join(t.TempDir(), "c.toml")
		if err := os.WriteFile(p, []byte("[channels.telegram]\n"+tc.in+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := LoadFrom(p, envMap(nil))
		if err != nil {
			t.Fatalf("%s: %v", tc.in, err)
		}
		if string(cfg.Channels.Telegram.ChatID) != tc.want {
			t.Errorf("%s: got %q", tc.in, cfg.Channels.Telegram.ChatID)
		}
	}
	p := filepath.Join(t.TempDir(), "c.toml")
	_ = os.WriteFile(p, []byte("[channels.telegram]\nchat_id = true\n"), 0o600)
	if _, err := LoadFrom(p, envMap(nil)); err == nil {
		t.Error("bool chat_id should fail")
	}
}

func writeTOML(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "c.toml")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestWindowsPathEscapeHint(t *testing.T) {
	const hint = `on Windows, write paths in single quotes, e.g. ca_bundle = 'C:\certs\ca.pem'`
	for _, body := range []string{
		`[general]` + "\n" + `ca_bundle = "C:\certs\ca.pem"`,
		`[general]` + "\n" + `log_file = "C:\Users\me\hb.log"`,
	} {
		_, err := LoadFrom(writeTOML(t, body), envMap(nil))
		if err == nil || !strings.Contains(err.Error(), hint) {
			t.Errorf("%q: err = %v", body, err)
		}
	}
	// Literal strings and forward slashes load fine.
	for _, body := range []string{
		`[general]` + "\n" + `ca_bundle = 'C:\certs\ca.pem'`,
		`[general]` + "\n" + `ca_bundle = "C:/certs/ca.pem"`,
	} {
		cfg, err := LoadFrom(writeTOML(t, body), envMap(nil))
		if err != nil || !strings.Contains(cfg.General.CABundle, "certs") {
			t.Errorf("%q: %v %+v", body, err, cfg.General)
		}
	}
	// A non-escape syntax error gets no hint.
	if _, err := LoadFrom(writeTOML(t, `[general`), envMap(nil)); err == nil || strings.Contains(err.Error(), "single quotes") {
		t.Errorf("unexpected hint: %v", err)
	}
}

func TestControlCharsInPaths(t *testing.T) {
	// "\t" and "\n" are valid TOML escapes, so these load as control characters.
	ca := writeTOML(t, "[general]\nca_bundle = \"C:\\tools\\new.pem\"\n")
	if _, err := LoadFrom(ca, envMap(nil)); err == nil || !strings.Contains(err.Error(), "ca_bundle") || !strings.Contains(err.Error(), "control characters") {
		t.Errorf("ca_bundle: %v", err)
	}
	lf := writeTOML(t, "[general]\nlog_file = \"C:\\tmp\"\n")
	if _, err := LoadFrom(lf, envMap(nil)); err == nil || !strings.Contains(err.Error(), "log_file") || !strings.Contains(err.Error(), "control characters") {
		t.Errorf("log_file: %v", err)
	}

	// Lenient (hook) mode: bad log_file falls back to the default with a
	// warning; a bad ca_bundle keeps the config loadable and is reported when
	// the bundle is used.
	cfg, warns, err := loadFrom(lf, envMap(nil), true)
	if err != nil || cfg.General.LogFile != "" || len(warns) != 1 || !strings.Contains(warns[0], "log_file") {
		t.Errorf("lenient log_file: %v %q %v", err, cfg.General.LogFile, warns)
	}
	cfg, _, err = loadFrom(ca, envMap(nil), true)
	if err != nil || cfg.General.CABundle == "" {
		t.Errorf("lenient ca_bundle: %v %+v", err, cfg.General)
	}
	if err := cfg.Validate(); err == nil {
		t.Error("strict Validate should still reject the bad ca_bundle")
	}
}

func TestRelativeFilePathsResolveAgainstConfigDir(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	abs := filepath.Join(t.TempDir(), "abs.pem")
	body := "[general]\nca_bundle = 'ca.pem'\nlog_file = 'logs/hb.log'\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	for name, load := range map[string]func() (Config, error){
		"strict": func() (Config, error) { return LoadFrom(path, envMap(nil)) },
		"lenient": func() (Config, error) {
			c, _, err := loadFrom(path, envMap(nil), true)
			return c, err
		},
	} {
		cfg, err := load()
		if err != nil {
			t.Fatal(name, err)
		}
		if cfg.General.CABundle != filepath.Join(dir, "ca.pem") || cfg.General.LogFile != filepath.Join(dir, "logs", "hb.log") {
			t.Errorf("%s: got %q %q", name, cfg.General.CABundle, cfg.General.LogFile)
		}
	}

	// Absolute file values are untouched.
	if err := os.WriteFile(path, []byte("[general]\nca_bundle = '"+abs+"'\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if cfg, err := LoadFrom(path, envMap(nil)); err != nil || cfg.General.CABundle != abs {
		t.Errorf("absolute: %q %v", cfg.General.CABundle, err)
	}

	// Relative env values keep process-cwd semantics: not resolved by LoadFrom.
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cwd0, _ := os.Getwd()
	cfg, err := LoadFrom(path, envMap(map[string]string{"HOOKBELL_CA_BUNDLE": "env.pem", "HOOKBELL_LOG_FILE": "env.log"}))
	if err != nil || cfg.General.CABundle != filepath.Join(cwd0, "env.pem") || cfg.General.LogFile != filepath.Join(cwd0, "env.log") {
		t.Errorf("env: %q %q %v", cfg.General.CABundle, cfg.General.LogFile, err)
	}

	// A leading ~ expands to the home directory.
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	if err := os.WriteFile(path, []byte("[general]\nca_bundle = '~/ca.pem'\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if cfg, err := LoadFrom(path, envMap(nil)); err != nil || cfg.General.CABundle != filepath.Join(home, "ca.pem") {
		t.Errorf("tilde: %q %v", cfg.General.CABundle, err)
	}
}

func TestLenientUnresolvablePathsDoNotFailLoad(t *testing.T) {
	// With no home directory a ~ path cannot be resolved on any OS.
	t.Setenv("HOME", "")
	t.Setenv("USERPROFILE", "")
	if _, err := os.UserHomeDir(); err == nil {
		t.Skip("home directory still resolvable")
	}
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte("[general]\nlog_file = '~/hb.log'\nca_bundle = '~/ca.pem'\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, warns, err := loadFrom(path, func(string) string { return "" }, true)
	if err != nil {
		t.Fatalf("lenient load failed: %v", err)
	}
	if cfg.General.LogFile != "" || len(warns) == 0 || cfg.General.CABundle != "~/ca.pem" {
		t.Errorf("log=%q ca=%q warns=%v", cfg.General.LogFile, cfg.General.CABundle, warns)
	}
	if _, err := LoadFrom(path, func(string) string { return "" }); err == nil {
		t.Error("strict load accepted an unresolvable path")
	}
}
