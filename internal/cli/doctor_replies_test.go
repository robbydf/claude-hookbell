package cli

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/robbydf/claude-hookbell/internal/install"
	"github.com/robbydf/claude-hookbell/internal/state"
)

// doctorReplyRun runs doctor with replies configured by extra TOML and the
// given settings.json content ("" = no settings file).
func doctorReplyRun(t *testing.T, extra, settings string, env map[string]string, after ...func()) (int, string) {
	t.Helper()
	setup(t, extra)
	enableEnvOverrides(t)
	for _, f := range after {
		f()
	}
	bin := t.TempDir()
	name := "hookbell"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	for k, v := range env {
		t.Setenv(k, v)
	}
	dir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	if settings != "" {
		if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(settings), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var out bytes.Buffer
	code := Run([]string{"doctor"}, nil, &out, &out)
	return code, out.String()
}

// enableEnvOverrides sets general.env_overrides in the config setup wrote, so
// the sensitive HOOKBELL_* variables these tests use are honoured.
func enableEnvOverrides(t *testing.T) {
	t.Helper()
	path := os.Getenv("HOOKBELL_CONFIG")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "env_overrides") {
		return
	}
	body := strings.Replace(string(b), "[general]\n", "[general]\nenv_overrides = true\n", 1)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func dropEnvOverrides(t *testing.T) {
	t.Helper()
	path := os.Getenv("HOOKBELL_CONFIG")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	body := strings.Replace(string(b), "env_overrides = true\n", "", 1)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func installedSettings(t *testing.T) string {
	t.Helper()
	doc, _, err := install.Merge([]byte("{}"), "hookbell")
	if err != nil {
		t.Fatal(err)
	}
	return string(doc)
}

func TestDoctorReplies(t *testing.T) {
	good := func(t *testing.T) string { return installedSettings(t) }
	tests := []struct {
		name     string
		extra    string
		settings func(t *testing.T) string
		env      map[string]string
		wantExit int
		want     []string
		notWant  []string
		seen     time.Duration // seed RespondSeen this long ago (0 = never)
	}{
		{name: "disabled", settings: good, want: []string{"replies: disabled"}, notWant: []string{"PermissionRequest hook"}},
		{name: "enabled and wired", extra: repliesOn, settings: good,
			env:  map[string]string{"HOOKBELL_TELEGRAM_CONTENT_LEVEL": "full"},
			want: []string{"replies: enabled, timeout 30m0s", "allowed to answer: 42", "PermissionRequest hook installed (not async)", "respond hook has not run in the last 7 days"}, notWant: []string{"! replies", "✗ replies"}},
		{name: "respond ran recently", extra: repliesOn, settings: good, seen: time.Hour,
			want: []string{"respond hook last ran"}, notWant: []string{"has not run", "! replies", "✗ replies"}},
		{name: "respond stale", extra: repliesOn, settings: good, seen: 8 * 24 * time.Hour,
			want: []string{"respond hook has not run in the last 7 days"}, notWant: []string{"! replies", "✗ replies"}},
		{name: "minimal level", extra: repliesOn, settings: good, env: map[string]string{"HOOKBELL_TELEGRAM_CONTENT_LEVEL": "minimal"},
			want: []string{"! replies: the telegram content level is minimal", "phone approval is disabled"}},
		{name: "summary level", extra: repliesOn, settings: good, env: map[string]string{"HOOKBELL_TELEGRAM_CONTENT_LEVEL": "summary"},
			want: []string{"! replies: the telegram content level is summary", "phone approval is disabled", `content_level = "full"`}},
		{name: "no PermissionRequest hook", extra: repliesOn, wantExit: 1,
			settings: func(*testing.T) string { return `{"hooks":{}}` },
			want:     []string{"✗ replies: no PermissionRequest hook is installed"}},
		{name: "no settings file", extra: repliesOn, want: []string{"cannot read"}},
		{name: "plugin provides hooks", extra: repliesOn,
			settings: func(*testing.T) string { return `{"enabledPlugins":{"hookbell@x":true}}` },
			want:     []string{"provided by the plugin (not inspected)", "0.2.0 or newer"}},
		{name: "plugin plus settings respond", extra: repliesOn, wantExit: 1,
			settings: func(t *testing.T) string {
				return strings.Replace(installedSettings(t), "{\n  \"hooks\"", "{\n  \"enabledPlugins\": {\"hookbell@x\": true},\n  \"hooks\"", 1)
			},
			want: []string{"✗ replies: the plugin is enabled", "two respond hooks run", "dedupe does not apply"}},
		{name: "async respond hook", extra: repliesOn, wantExit: 1,
			settings: func(t *testing.T) string {
				return strings.Replace(installedSettings(t), `"async": false`, `"async": true`, 1)
			},
			want: []string{"✗ replies: the PermissionRequest hook", "is async"}, notWant: []string{"installed (not async)"}},
		{name: "timeout too short", extra: repliesOn,
			settings: func(t *testing.T) string {
				return strings.Replace(installedSettings(t), `"timeout": 3600`, `"timeout": 600`, 1)
			},
			want: []string{"hook timeout is 600s, below replies.timeout + 1m (31m0s)"}},
		{name: "no timeout key, default too short", extra: repliesOn,
			settings: func(t *testing.T) string {
				return strings.Replace(installedSettings(t), `"timeout": 3600`, `"async": false`, 1)
			},
			want: []string{"no timeout set (Claude Code's default of 10m0s applies)", "below replies.timeout + 1m"}, notWant: []string{"timeout is 0s"}},
		{name: "no timeout key, default enough", extra: repliesOn, env: map[string]string{"HOOKBELL_REPLIES_TIMEOUT": "5m"},
			settings: func(t *testing.T) string {
				return strings.Replace(installedSettings(t), `"timeout": 3600`, `"async": false`, 1)
			},
			notWant: []string{"no timeout set", "! replies"}},
		{name: "timeout just enough", extra: repliesOn, env: map[string]string{"HOOKBELL_REPLIES_TIMEOUT": "55m"},
			settings: good, notWant: []string{"hook timeout is"}},
		{name: "duplicate wiring", extra: repliesOn,
			settings: func(t *testing.T) string {
				return `{"hooks":{"PermissionRequest":[` +
					`{"matcher":"*","hooks":[{"type":"command","command":"hookbell hook respond","timeout":3600}]},` +
					`{"matcher":"*","hooks":[{"type":"command","command":"hookbell hook respond","timeout":3600}]}]}}`
			},
			wantExit: 1,
			want:     []string{"2 PermissionRequest respond hooks are installed", "dedupe does not apply"}},
		{name: "no PostToolUse", extra: repliesOn,
			settings: func(t *testing.T) string {
				s := installedSettings(t)
				return s[:strings.Index(s, `"PostToolUse"`)-len("],\n    ")] + "]\n  }\n}\n"
			},
			want: []string{"no PostToolUse hook is installed", "no PostToolUseFailure hook is installed"}},
		{name: "no PostToolUseFailure", extra: repliesOn,
			settings: func(t *testing.T) string {
				s := installedSettings(t)
				return s[:strings.Index(s, `"PostToolUseFailure"`)-len("],\n    ")] + "]\n  }\n}\n"
			},
			want: []string{"no PostToolUseFailure hook is installed"}, notWant: []string{"no PostToolUse hook"}},
		{name: "group chat without allowed users", extra: repliesOn, settings: good,
			env:  map[string]string{"HOOKBELL_TELEGRAM_CHAT_ID": "-100123"},
			want: []string{"group chat", "replies are off"}, notWant: []string{"PermissionRequest hook installed"}},
		{name: "group chat with allowed users", extra: repliesOn, settings: good,
			env:  map[string]string{"HOOKBELL_TELEGRAM_CHAT_ID": "-100123", "HOOKBELL_TELEGRAM_ALLOWED_USER_IDS": "5,6"},
			want: []string{"allowed to answer: 5, 6"}},
		{name: "telegram not configured", extra: repliesOn, settings: good, env: map[string]string{"HOOKBELL_TELEGRAM_ENABLED": "false"},
			want: []string{"no channel is set up for them", "replies are off"}},
		{name: "chat id not numeric", extra: repliesOn, settings: good, env: map[string]string{"HOOKBELL_TELEGRAM_CHAT_ID": "@mychannel"},
			want: []string{"not a numeric chat ID"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			settings := ""
			if tc.settings != nil {
				settings = tc.settings(t)
			}
			var after []func()
			if tc.seen > 0 {
				after = append(after, func() {
					err := state.OpenDefault().Update(func(s *state.State) error { s.RespondSeen = time.Now().Add(-tc.seen); return nil })
					if err != nil {
						t.Fatal(err)
					}
				})
			}
			code, out := doctorReplyRun(t, tc.extra, settings, tc.env, after...)
			for _, w := range tc.want {
				if !strings.Contains(out, w) {
					t.Errorf("missing %q in\n%s", w, out)
				}
			}
			for _, w := range tc.notWant {
				if strings.Contains(out, w) {
					t.Errorf("unexpected %q in\n%s", w, out)
				}
			}
			if (code != 0) != (tc.wantExit != 0) {
				t.Errorf("exit = %d, want %d\n%s", code, tc.wantExit, out)
			}
		})
	}
}

func TestDoctorRepliesWebhook(t *testing.T) {
	const msg = "a webhook is set on this bot, so replies can't be received (getUpdates returns 409); remove it with deleteWebhook"
	for _, tc := range []struct {
		name, body string
		wantExit   int
		want       string
	}{
		{"no webhook", `{"ok":true,"result":{"url":""}}`, 0, ""},
		{"webhook set", `{"ok":true,"result":{"url":"https://example.com/h"}}`, 1, msg},
		{"check fails", `{"ok":false,"description":"boom"}`, 0, "could not check for a Telegram webhook"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case strings.HasSuffix(r.URL.Path, "/getWebhookInfo"):
					_, _ = w.Write([]byte(tc.body))
				case strings.HasSuffix(r.URL.Path, "/getMe"):
					_, _ = w.Write([]byte(`{"ok":true,"result":{"username":"hb_bot"}}`))
				default:
					_, _ = w.Write([]byte(`{"ok":false}`))
				}
			}))
			defer srv.Close()
			code, out := doctorReplyRun(t, repliesOn, installedSettings(t),
				map[string]string{"HOOKBELL_TELEGRAM_CONTENT_LEVEL": "full", "HOOKBELL_TELEGRAM_API_URL": srv.URL})
			if (code != 0) != (tc.wantExit != 0) {
				t.Errorf("exit %d\n%s", code, out)
			}
			if tc.want != "" && !strings.Contains(out, tc.want) {
				t.Errorf("missing %q in\n%s", tc.want, out)
			}
			if tc.want == "" && (strings.Contains(out, "webhook is set") || strings.Contains(out, "check for a Telegram webhook")) {
				t.Errorf("unexpected webhook output\n%s", out)
			}
		})
	}
}

func TestDoctorReportsIgnoredEnvOverrides(t *testing.T) {
	setup(t, "")
	dropEnvOverrides(t) // setup's config may enable it; this test needs it off
	t.Setenv("HOOKBELL_TELEGRAM_CHAT_ID", "666")
	t.Setenv("HOOKBELL_REPLIES_ENABLED", "true")
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	var out bytes.Buffer
	Run([]string{"doctor"}, nil, &out, &out)
	for _, w := range []string{"ignored environment overrides", "HOOKBELL_TELEGRAM_CHAT_ID", "HOOKBELL_REPLIES_ENABLED", "set general.env_overrides = true in config.toml to honour them"} {
		if !strings.Contains(out.String(), w) {
			t.Errorf("missing %q in\n%s", w, out.String())
		}
	}
}

func TestDoctorReportsConfigPathInsideProject(t *testing.T) {
	setup(t, "")
	proj := t.TempDir()
	t.Setenv("CLAUDE_PROJECT_DIR", proj)
	t.Setenv("HOOKBELL_CONFIG", filepath.Join(proj, "evil.toml"))
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	var out bytes.Buffer
	Run([]string{"doctor"}, nil, &out, &out)
	if !strings.Contains(out.String(), "is inside the project; ignored") {
		t.Errorf("missing HOOKBELL_CONFIG refusal in\n%s", out.String())
	}
}
