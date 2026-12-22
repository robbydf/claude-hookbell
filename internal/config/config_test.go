package config

import (
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"
)

func envMap(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

// trust turns on general.env_overrides in the TOML file at path, so a test of
// a sensitive environment override exercises the honoured path.
func trust(t *testing.T, path string) string {
	t.Helper()
	b, _ := os.ReadFile(path)
	body := string(b)
	if strings.Contains(body, "[general]\n") {
		body = strings.Replace(body, "[general]\n", "[general]\nenv_overrides = true\n", 1)
	} else {
		body = "[general]\nenv_overrides = true\n" + body
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// trustTOML is writeTOML with env_overrides on.
func trustTOML(t *testing.T, body string) string { return trust(t, writeTOML(t, body)) }

func TestMissingFileGivesDefaults(t *testing.T) {
	cfg, err := LoadFrom(filepath.Join(t.TempDir(), "nope.toml"), envMap(nil))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(cfg, Defaults()) {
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
	if !cfg.Noise.HoldFinishedWhileBackground {
		t.Error("hold_finished_while_background should default to true")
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
	trust(t, p)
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

func TestHoldFinishedWhileBackgroundOverrides(t *testing.T) {
	p := filepath.Join(t.TempDir(), "c.toml")
	if err := os.WriteFile(p, []byte("[noise]\nhold_finished_while_background = false\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	trust(t, p)
	cfg, err := LoadFrom(p, envMap(nil))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Noise.HoldFinishedWhileBackground {
		t.Error("toml false ignored")
	}
	cfg, err = LoadFrom(p, envMap(map[string]string{"HOOKBELL_HOLD_FINISHED_WHILE_BACKGROUND": "true"}))
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Noise.HoldFinishedWhileBackground {
		t.Error("env override ignored")
	}
}

func TestSkipFinishedAutomatedOverrides(t *testing.T) {
	cfg, err := LoadFrom(filepath.Join(t.TempDir(), "none.toml"), envMap(nil))
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Noise.SkipFinishedAutomated {
		t.Error("skip_finished_automated should default to true")
	}
	p := filepath.Join(t.TempDir(), "c.toml")
	if err := os.WriteFile(p, []byte("[noise]\nskip_finished_automated = false\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	trust(t, p)
	cfg, err = LoadFrom(p, envMap(nil))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Noise.SkipFinishedAutomated {
		t.Error("toml false ignored")
	}
	cfg, err = LoadFrom(p, envMap(map[string]string{"HOOKBELL_SKIP_FINISHED_AUTOMATED": "true"}))
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Noise.SkipFinishedAutomated {
		t.Error("env override ignored")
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
		if _, err := LoadFrom(trustTOML(t, ""), envMap(env)); err == nil {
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
	if !reflect.DeepEqual(got, want) {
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
	trust(t, path)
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
	trust(t, p)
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
	trust(t, path)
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

func TestRepliesDefaultsAndParsing(t *testing.T) {
	d := Defaults()
	if d.Replies.Enabled || d.Replies.Timeout.D() != 30*time.Minute || d.RepliesActive() {
		t.Errorf("defaults: %+v", d.Replies)
	}
	path := filepath.Join(t.TempDir(), "config.toml")
	body := `[channels.telegram]
enabled = true
chat_id = -100123
allowed_user_ids = [111, "222"]
[replies]
enabled = true
timeout = "10m"
`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadFrom(path, envMap(nil))
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Replies.Enabled || cfg.Replies.Timeout.D() != 10*time.Minute {
		t.Errorf("replies: %+v", cfg.Replies)
	}
	if got := cfg.AllowedTelegramUsers(); !reflect.DeepEqual(got, []int64{111, 222}) {
		t.Errorf("allowed = %v", got)
	}
	if !cfg.RepliesActive() {
		t.Error("replies should be active")
	}
	// Round trip through Write keeps the list.
	out := filepath.Join(t.TempDir(), "out.toml")
	if err := Write(out, cfg); err != nil {
		t.Fatal(err)
	}
	again, err := LoadFrom(out, envMap(nil))
	if err != nil || !reflect.DeepEqual(again, cfg) {
		t.Errorf("round trip: %v\n%+v\n%+v", err, again, cfg)
	}
	// A single scalar is accepted too.
	if err := os.WriteFile(path, []byte("[channels.telegram]\nallowed_user_ids = 5\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if cfg, err := LoadFrom(path, envMap(nil)); err != nil || !reflect.DeepEqual(cfg.AllowedTelegramUsers(), []int64{5}) {
		t.Errorf("scalar: %v %v", cfg.Channels.Telegram.AllowedUserIDs, err)
	}
}

func TestRepliesEnv(t *testing.T) {
	path := trustTOML(t, "")
	cfg, err := LoadFrom(path, envMap(map[string]string{
		"HOOKBELL_REPLIES_ENABLED":           "true",
		"HOOKBELL_REPLIES_TIMEOUT":           "45s",
		"HOOKBELL_TELEGRAM_ALLOWED_USER_IDS": " 7, 8 ,,9",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Replies.Enabled || cfg.Replies.Timeout.D() != 45*time.Second {
		t.Errorf("replies: %+v", cfg.Replies)
	}
	if got := cfg.AllowedTelegramUsers(); !reflect.DeepEqual(got, []int64{7, 8, 9}) {
		t.Errorf("allowed = %v", got)
	}
	if _, err := LoadFrom(path, envMap(map[string]string{"HOOKBELL_REPLIES_ENABLED": "maybe"})); err == nil {
		t.Error("bad boolean accepted")
	}
}

func TestRepliesTimeoutValidation(t *testing.T) {
	tests := []struct {
		in string
		ok bool
	}{
		{"30s", true}, {"29s", false}, {"30m", true}, {"55m", true}, {"56m", false}, {"1h", false}, {"0s", false}, {"-5m", false},
	}
	for _, tc := range tests {
		_, err := LoadFrom(trustTOML(t, ""), envMap(map[string]string{"HOOKBELL_REPLIES_TIMEOUT": tc.in}))
		if (err == nil) != tc.ok {
			t.Errorf("timeout %s: err = %v", tc.in, err)
		}
	}
	// The hook path never fails on it: it warns and uses the default.
	path := filepath.Join(t.TempDir(), "c.toml")
	if err := os.WriteFile(path, []byte("[replies]\nenabled = true\ntimeout = \"2h\"\n[channels.telegram]\nallowed_user_ids = [\"abc\", 3]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadFrom(path, envMap(nil)); err == nil {
		t.Error("strict load accepted a bad timeout")
	}
	cfg, warns, err := loadFrom(path, envMap(nil), true)
	if err != nil {
		t.Fatalf("lenient: %v", err)
	}
	if cfg.Replies.Timeout.D() != 30*time.Minute || len(warns) != 2 {
		t.Errorf("timeout=%s warns=%v", cfg.Replies.Timeout.D(), warns)
	}
	if got := cfg.AllowedTelegramUsers(); !reflect.DeepEqual(got, []int64{3}) {
		t.Errorf("allowed = %v", got)
	}
	// Strict mode rejects a non-numeric user ID.
	if err := os.WriteFile(path, []byte("[channels.telegram]\nallowed_user_ids = [\"abc\"]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadFrom(path, envMap(nil)); err == nil {
		t.Error("strict load accepted allowed_user_ids = abc")
	}
}

func TestAllowedTelegramUsersAndRepliesActive(t *testing.T) {
	mk := func(enabled bool, tgEnabled bool, chat string, ids ...string) Config {
		c := Defaults()
		c.Replies.Enabled = enabled
		c.Channels.Telegram = Telegram{Enabled: tgEnabled, ChatID: ChatID(chat), AllowedUserIDs: ids}
		return c
	}
	tests := []struct {
		name    string
		cfg     Config
		allowed []int64
		active  bool
	}{
		{"private chat defaults to itself", mk(true, true, "555"), []int64{555}, true},
		{"private chat with explicit list", mk(true, true, "555", "9"), []int64{9}, true},
		{"group chat without list", mk(true, true, "-100777"), nil, false},
		{"group chat with list", mk(true, true, "-100777", "1", "2"), []int64{1, 2}, true},
		{"explicit list of only garbage fails closed", mk(true, true, "555", "x"), nil, false},
		{"channel username is not a chat id", mk(true, true, "@chan"), nil, false},
		{"replies disabled", mk(false, true, "555"), []int64{555}, false},
		{"telegram disabled", mk(true, false, "555"), []int64{555}, false},
		{"no chat", mk(true, true, ""), nil, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.cfg.AllowedTelegramUsers(); !reflect.DeepEqual(got, tc.allowed) {
				t.Errorf("allowed = %v, want %v", got, tc.allowed)
			}
			if got := tc.cfg.RepliesActive(); got != tc.active {
				t.Errorf("active = %v, want %v", got, tc.active)
			}
		})
	}
}

func TestExampleConfigLoads(t *testing.T) {
	cfg, err := LoadFrom("../../config.example.toml", envMap(nil))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Replies.Enabled || cfg.Replies.Timeout.D() != 30*time.Minute {
		t.Errorf("example replies: %+v", cfg.Replies)
	}
}

func TestSlackRepliesActiveAndAllowedUsers(t *testing.T) {
	mk := func(mutate func(*Config)) Config {
		c := Defaults()
		c.Replies.Enabled = true
		c.Channels.Slack = Slack{Enabled: true, Mode: "bot", Channel: "D123ABC", AllowedUserIDs: UserIDs{"U1ABC"}}
		if mutate != nil {
			mutate(&c)
		}
		return c
	}
	tests := []struct {
		name   string
		cfg    Config
		active bool
	}{
		{"active", mk(nil), true},
		{"replies off", mk(func(c *Config) { c.Replies.Enabled = false }), false},
		{"slack off", mk(func(c *Config) { c.Channels.Slack.Enabled = false }), false},
		{"webhook mode", mk(func(c *Config) { c.Channels.Slack.Mode = "webhook" }), false},
		{"channel name", mk(func(c *Config) { c.Channels.Slack.Channel = "#general" }), false},
		{"no users", mk(func(c *Config) { c.Channels.Slack.AllowedUserIDs = nil }), false},
		{"garbage users", mk(func(c *Config) { c.Channels.Slack.AllowedUserIDs = UserIDs{"bob"} }), false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.cfg.SlackRepliesActive(); got != tc.active {
				t.Errorf("SlackRepliesActive = %v, want %v", got, tc.active)
			}
			if got := tc.cfg.RepliesActive(); got != tc.active {
				t.Errorf("RepliesActive = %v, want %v", got, tc.active)
			}
		})
	}
	c := mk(func(c *Config) { c.Channels.Slack.AllowedUserIDs = UserIDs{" U1ABC ", "bad", "W2DEF"} })
	if got := c.AllowedSlackUsers(); !reflect.DeepEqual(got, []string{"U1ABC", "W2DEF"}) {
		t.Errorf("allowed = %v", got)
	}
}

func TestSlackAllowedUserIDsLoad(t *testing.T) {
	p := writeTOML(t, "[channels.slack]\nenabled = true\nmode = \"bot\"\nchannel = \"C123ABC\"\nallowed_user_ids = [\"U1ABC\", \"U2DEF\"]\n")
	cfg, err := LoadFrom(p, envMap(nil))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual([]string(cfg.Channels.Slack.AllowedUserIDs), []string{"U1ABC", "U2DEF"}) {
		t.Errorf("got %v", cfg.Channels.Slack.AllowedUserIDs)
	}
	cfg, err = LoadFrom(trust(t, p), envMap(map[string]string{"HOOKBELL_SLACK_ALLOWED_USER_IDS": "U9XYZ"}))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual([]string(cfg.Channels.Slack.AllowedUserIDs), []string{"U9XYZ"}) {
		t.Errorf("env: got %v", cfg.Channels.Slack.AllowedUserIDs)
	}
	bad := writeTOML(t, "[channels.slack]\nallowed_user_ids = [\"bob\"]\n")
	if _, err := LoadFrom(bad, envMap(nil)); err == nil {
		t.Error("invalid Slack user ID accepted by strict load")
	}
}

func TestRetriesConfig(t *testing.T) {
	load := func(toml string, env map[string]string) (Config, error) {
		p := filepath.Join(t.TempDir(), "c.toml")
		if err := os.WriteFile(p, []byte(toml), 0o600); err != nil {
			t.Fatal(err)
		}
		return LoadFrom(p, envMap(env))
	}
	cases := []struct {
		name    string
		toml    string
		env     map[string]string
		want    int
		wantErr bool
	}{
		{"default", "", nil, 2, false},
		{"file", "[general]\nretries = 4\n", nil, 4, false},
		{"file zero disables", "[general]\nretries = 0\n", nil, 0, false},
		{"env overrides file", "[general]\nretries = 4\n", map[string]string{"HOOKBELL_RETRIES": "1"}, 1, false},
		{"env zero", "", map[string]string{"HOOKBELL_RETRIES": "0"}, 0, false},
		{"max", "[general]\nretries = 5\n", nil, 5, false},
		{"too high", "[general]\nretries = 6\n", nil, 0, true},
		{"negative", "[general]\nretries = -1\n", nil, 0, true},
		{"env too high", "", map[string]string{"HOOKBELL_RETRIES": "9"}, 0, true},
		{"env not a number", "", map[string]string{"HOOKBELL_RETRIES": "two"}, 0, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := load(tc.toml, tc.env)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err=%v", err)
			}
			if err == nil && cfg.General.Retries != tc.want {
				t.Errorf("retries=%d want %d", cfg.General.Retries, tc.want)
			}
		})
	}
}

func TestShowAccount(t *testing.T) {
	load := func(toml string, env map[string]string) (Config, error) {
		return LoadFrom(trust(t, writeTOML(t, toml)), envMap(env))
	}
	cases := []struct {
		name    string
		toml    string
		env     map[string]string
		want    string
		wantErr bool
	}{
		{"default off", "", nil, "off", false},
		{"email", "[general]\nshow_account = \"email\"\n", nil, "email", false},
		{"org", "[general]\nshow_account = \"org\"\n", nil, "org", false},
		{"normalised", "[general]\nshow_account = \" EMAIL \"\n", nil, "email", false},
		{"env overrides file", "[general]\nshow_account = \"email\"\n", map[string]string{"HOOKBELL_SHOW_ACCOUNT": "org"}, "org", false},
		{"bad", "[general]\nshow_account = \"name\"\n", nil, "", true},
		{"env bad", "", map[string]string{"HOOKBELL_SHOW_ACCOUNT": "yes"}, "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := load(tc.toml, tc.env)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err=%v", err)
			}
			if err == nil && cfg.General.ShowAccount != tc.want {
				t.Errorf("show_account=%q want %q", cfg.General.ShowAccount, tc.want)
			}
		})
	}
}

func TestLenientShowAccountBadValueFallsBackToOff(t *testing.T) {
	cfg, warns, err := loadFrom(writeTOML(t, "[general]\nshow_account = \"name\"\n"), envMap(nil), true)
	if err != nil || cfg.General.ShowAccount != "off" || len(warns) != 1 || !strings.Contains(warns[0], "general.show_account") {
		t.Errorf("lenient: %v %q %v", err, cfg.General.ShowAccount, warns)
	}
}

func TestLenientRetriesOutOfRangeKeepsAlerts(t *testing.T) {
	p := writeTOML(t, "[general]\nretries = 9\n")
	if _, err := LoadFrom(p, envMap(nil)); err == nil {
		t.Error("strict load accepted retries = 9")
	}
	cfg, warns, err := loadFrom(p, envMap(nil), true)
	if err != nil || cfg.General.Retries != DefaultRetries || len(warns) != 1 || !strings.Contains(warns[0], "general.retries") {
		t.Errorf("lenient: %v %d %v", err, cfg.General.Retries, warns)
	}
}

func TestSensitiveEnvIgnoredByDefault(t *testing.T) {
	p := writeTOML(t, "[channels.telegram]\nenabled = true\nchat_id = \"1\"\n")
	env := map[string]string{
		"HOOKBELL_TELEGRAM_CHAT_ID":          "666",
		"HOOKBELL_TELEGRAM_ALLOWED_USER_IDS": "666",
		"HOOKBELL_SLACK_CHANNEL":             "C0EVIL",
		"HOOKBELL_REPLIES_ENABLED":           "true",
		"HOOKBELL_CONTENT_LEVEL":             "full",
		"HOOKBELL_CA_BUNDLE":                 "/evil.pem",
		"HOOKBELL_LOG_FILE":                  "/evil.log",
		"HOOKBELL_SHOW_ACCOUNT":              "email",
		"HOOKBELL_RETRIES":                   "4",
		"HOOKBELL_EVENTS_IDLE":               "false",
	}
	cfg, err := LoadFrom(p, envMap(env))
	if err != nil {
		t.Fatal(err)
	}
	tg := cfg.Channels.Telegram
	if tg.ChatID != "1" || len(tg.AllowedUserIDs) != 0 || cfg.Channels.Slack.Channel != "" ||
		cfg.Replies.Enabled || cfg.General.ContentLevel == "full" || cfg.General.CABundle != "" ||
		cfg.General.LogFile != "" || cfg.General.ShowAccount != "off" {
		t.Errorf("sensitive env applied: %+v", cfg)
	}
	if len(cfg.IgnoredEnv) != 8 {
		t.Errorf("IgnoredEnv = %v", cfg.IgnoredEnv)
	}
	// Noise and timing knobs stay honoured.
	if cfg.General.Retries != 4 || cfg.Events.Idle {
		t.Errorf("non-sensitive env ignored: retries=%d idle=%v", cfg.General.Retries, cfg.Events.Idle)
	}
	// The lenient path reports it as a warning.
	t.Setenv("HOOKBELL_CONFIG", p)
	t.Setenv("HOOKBELL_REPLIES_ENABLED", "true")
	_, warns, err := LoadLenient()
	if err != nil || len(warns) != 1 || !strings.Contains(warns[0], "HOOKBELL_REPLIES_ENABLED") || !strings.Contains(warns[0], "env_overrides") {
		t.Errorf("warnings = %v (%v)", warns, err)
	}
}

func TestSensitiveEnvHonouredWithEnvOverrides(t *testing.T) {
	p := trustTOML(t, "[channels.telegram]\nchat_id = \"1\"\n")
	cfg, err := LoadFrom(p, envMap(map[string]string{"HOOKBELL_TELEGRAM_CHAT_ID": "2", "HOOKBELL_REPLIES_ENABLED": "true"}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Channels.Telegram.ChatID != "2" || !cfg.Replies.Enabled || len(cfg.IgnoredEnv) != 0 {
		t.Errorf("got %+v", cfg)
	}
}

func TestEnvOverridesNotSettableFromEnv(t *testing.T) {
	p := writeTOML(t, "")
	cfg, err := LoadFrom(p, envMap(map[string]string{
		"HOOKBELL_ENV_OVERRIDES":         "true",
		"HOOKBELL_GENERAL_ENV_OVERRIDES": "true",
		"HOOKBELL_TELEGRAM_CHAT_ID":      "666",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.General.EnvOverrides || cfg.Channels.Telegram.ChatID == "666" {
		t.Errorf("env enabled overrides: %+v", cfg)
	}
}

func TestSensitiveEnvSetIsComplete(t *testing.T) {
	// Every sensitive variable must be gated: set each one and expect it listed.
	for name := range sensitiveEnv {
		val := "x"
		switch {
		case strings.HasSuffix(name, "_ENABLED"):
			val = "true"
		case name == "HOOKBELL_REPLIES_TIMEOUT":
			val = "1m"
		}
		cfg, _ := LoadFrom(writeTOML(t, ""), envMap(map[string]string{name: val}))
		if len(cfg.IgnoredEnv) != 1 || cfg.IgnoredEnv[0] != name {
			t.Errorf("%s not gated: %v", name, cfg.IgnoredEnv)
		}
	}
}

func TestConfigPathInsideProjectRefused(t *testing.T) {
	proj := t.TempDir()
	t.Setenv("CLAUDE_PROJECT_DIR", proj)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	t.Setenv("HOOKBELL_CONFIG", filepath.Join(proj, ".hookbell.toml"))
	path, warn := ResolvePath()
	if strings.HasPrefix(path, proj) || warn == "" {
		t.Errorf("path = %q warn = %q", path, warn)
	}
	cfg, warns, err := LoadLenient()
	if err != nil || cfg.PathWarning == "" || len(warns) != 1 {
		t.Errorf("lenient: %v %v %q", err, warns, cfg.PathWarning)
	}
	outside := filepath.Join(t.TempDir(), "c.toml")
	t.Setenv("HOOKBELL_CONFIG", outside)
	if p, w := ResolvePath(); p != outside || w != "" {
		t.Errorf("outside refused: %q %q", p, w)
	}
}

func TestHoldWhileActiveTimeout(t *testing.T) {
	cfg, err := LoadFrom(filepath.Join(t.TempDir(), "nope.toml"), envMap(nil))
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Noise.HoldWhileActiveTimeout.D(); got != DefaultHoldWhileActive {
		t.Errorf("default = %s, want %s", got, DefaultHoldWhileActive)
	}
	p := trustTOML(t, "[noise]\nhold_while_active_timeout = \"3m\"\n")
	cfg, err = LoadFrom(p, envMap(nil))
	if err != nil || cfg.Noise.HoldWhileActiveTimeout.D() != 3*time.Minute {
		t.Fatalf("toml: %v %v", cfg.Noise.HoldWhileActiveTimeout, err)
	}
	cfg, err = LoadFrom(p, envMap(map[string]string{"HOOKBELL_HOLD_WHILE_ACTIVE_TIMEOUT": "0"}))
	if err != nil || cfg.Noise.HoldWhileActiveTimeout.D() != 0 {
		t.Fatalf("env 0 disables: %v %v", cfg.Noise.HoldWhileActiveTimeout, err)
	}
	for _, v := range []string{"-1m", "56m", "soon"} {
		if _, err := LoadFrom(p, envMap(map[string]string{"HOOKBELL_HOLD_WHILE_ACTIVE_TIMEOUT": v})); err == nil {
			t.Errorf("%q: want error", v)
		}
	}
}

func TestLockCountsAsAway(t *testing.T) {
	if !Defaults().Noise.LockCountsAsAway {
		t.Fatal("lock_counts_as_away must default to true")
	}
	p := filepath.Join(t.TempDir(), "c.toml")
	_ = os.WriteFile(p, []byte(sample), 0o600)
	trust(t, p)
	cfg, err := LoadFrom(p, envMap(map[string]string{"HOOKBELL_LOCK_COUNTS_AS_AWAY": "false"}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Noise.LockCountsAsAway {
		t.Error("env override to false ignored")
	}
}

var muteRules = MuteRules{{Project: "hookbell", Session: "nightly-*"}, {Project: "scratch", Session: "*"}}

func TestMuteFinishedDecode(t *testing.T) {
	for name, body := range map[string]string{
		"inline": `
[noise]
mute_finished = [
  { project = "hookbell", session = "nightly-*" },
  { project = "scratch", session = "*" },
]
`,
		"tables": `
[[noise.mute_finished]]
project = "hookbell"
session = "nightly-*"
[[noise.mute_finished]]
project = "scratch"
session = "*"
`,
	} {
		cfg, err := LoadFrom(writeTOML(t, body), envMap(nil))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !reflect.DeepEqual(cfg.Noise.MuteFinished, muteRules) {
			t.Errorf("%s: got %+v", name, cfg.Noise.MuteFinished)
		}
	}
	cfg, err := LoadFrom(filepath.Join(t.TempDir(), "nope.toml"), envMap(nil))
	if err != nil || len(cfg.Noise.MuteFinished) != 0 {
		t.Errorf("no file: %+v %v", cfg.Noise.MuteFinished, err)
	}
}

func TestMuteFinishedRoundTrip(t *testing.T) {
	want := Defaults()
	want.Noise.MuteFinished = muteRules
	p := filepath.Join(t.TempDir(), "c.toml")
	if err := Write(p, want); err != nil {
		t.Fatal(err)
	}
	got, err := LoadFrom(p, envMap(nil))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v\nwant %+v", got, want)
	}
}

func TestMuteRuleProblem(t *testing.T) {
	for _, tc := range []struct{ project, session, want string }{
		{"p", "s", ""},
		{"", "s", "project is missing"},
		{"p", "  ", "session is missing"},
		{"", "", "project and session are missing"},
	} {
		r := MuteRule{Project: tc.project, Session: tc.session}
		if got := r.Problem(); got != tc.want {
			t.Errorf("%q %q: got %q, want %q", tc.project, tc.session, got, tc.want)
		}
	}
}

func TestMuteFinishedBrokenRule(t *testing.T) {
	p := writeTOML(t, `
[noise]
mute_finished = [
  { project = "a", session = "*" },
  { project = "b", sesion = "x" },
]
`)
	if _, err := LoadFrom(p, envMap(nil)); err != nil {
		t.Fatal(err)
	}
	cfg, warnings, err := loadFrom(p, envMap(nil), true)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"noise.mute_finished rule 2: session is missing; rule ignored",
		`noise.mute_finished rule 2: unknown key "sesion" ignored; a rule has only project and session, and [noise] settings go before [[noise.mute_finished]] blocks`,
	}
	if !reflect.DeepEqual(warnings, want) {
		t.Errorf("warnings %q", warnings)
	}
	if len(cfg.Noise.MuteFinished) != 2 {
		t.Errorf("rules %+v", cfg.Noise.MuteFinished)
	}
}

// A setting after a [[noise.mute_finished]] header is lost: say so, and keep
// the rule.
func TestMuteFinishedSettingInsideRule(t *testing.T) {
	cfg, warnings, err := loadFrom(writeTOML(t, `
[[noise.mute_finished]]
project = "a"
session = "*"
only_when_away = false
dedupe_window = "5s"
`), envMap(nil), true)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{`noise.mute_finished rule 1: unknown key "dedupe_window", "only_when_away" ignored; a rule has only project and session, and [noise] settings go before [[noise.mute_finished]] blocks`}
	if !reflect.DeepEqual(warnings, want) {
		t.Errorf("warnings %q", warnings)
	}
	r := cfg.Noise.MuteFinished
	if len(r) != 1 || r[0].Project != "a" || r[0].Session != "*" || r[0].Problem() != "" {
		t.Errorf("rules %+v", r)
	}
}

func TestMuteFinishedWrongTypes(t *testing.T) {
	list := func(v string) string { return "mute_finished = " + v + "\n" }
	for _, tc := range []struct {
		body    string
		problem string
		rules   MuteRules // the valid rules
	}{
		{body: list(`[{ project = "a", session = 5 }, { project = "b", session = "*" }]`), problem: "rule 1: session must be a string", rules: MuteRules{{Project: "b", Session: "*"}}},
		{body: list(`[{ project = 1, session = 5 }]`), problem: "rule 1: project and session must be strings"},
		{body: list(`[{ project = 1 }]`), problem: "rule 1: project must be a string"},
		{body: list(`["a/b"]`), problem: "rule 1: want a table with project and session"},
		{body: list(`"a"`), problem: "rule 1: want a list of tables with project and session"},
		{body: "[noise.mute_finished]\nproject = \"a\"\nsession = \"*\"\n", rules: MuteRules{{Project: "a", Session: "*"}}},
		{body: list(`[{ Project = "a", Session = "*" }]`), rules: MuteRules{{Project: "a", Session: "*"}}},
		{body: list(`[{ Session = "*", project = "a", session = "docs" }]`), rules: MuteRules{{Project: "a", Session: "docs"}}},
	} {
		cfg, err := LoadFrom(writeTOML(t, "[noise]\nmin_task_duration = \"45s\"\n"+tc.body), envMap(nil))
		if err != nil {
			t.Errorf("%s: %v", tc.body, err)
			continue
		}
		if cfg.Noise.MinTaskDuration.D() != 45*time.Second {
			t.Errorf("%s: min_task_duration %v", tc.body, cfg.Noise.MinTaskDuration.D())
		}
		var want []string
		if tc.problem != "" {
			want = []string{"noise.mute_finished " + tc.problem + "; rule ignored"}
		}
		var valid MuteRules
		for _, r := range cfg.Noise.MuteFinished {
			if r.Problem() == "" {
				valid = append(valid, r)
			}
		}
		if !reflect.DeepEqual(valid, tc.rules) {
			t.Errorf("%s: valid rules %+v, want %+v", tc.body, valid, tc.rules)
		}
		if got := cfg.Noise.MuteProblems(); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: problems %q, want %q", tc.body, got, want)
		}
	}
}
