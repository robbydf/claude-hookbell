package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/robbydf/claude-hookbell/internal/config"
	"github.com/robbydf/claude-hookbell/internal/secrets"
)

func TestInitWizardBoth(t *testing.T) {
	f := setup(t, "")
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "new", "config.toml")
	t.Setenv("HOOKBELL_CONFIG", cfgPath)
	t.Setenv("HOOKBELL_SLACK_BOT_TOKEN", "")
	t.Setenv("HOOKBELL_TELEGRAM_BOT_TOKEN", "")
	be := &fakeBackend{}
	secretStore = func() *secrets.Store { return secrets.NewWith(be, func(string) string { return "" }) }
	telegramDiscoverTimeout = 5 * time.Second

	script := strings.Join([]string{
		"both",
		"bot", "xoxb-wizard-token-9999", "dm", "U123", "n", // no Slack replies
		"123456:WIZARDtokenABCdef", "y",
		"full",
		"",  // keep noise defaults
		"n", // no install
		"y", // test alert
	}, "\n") + "\n"
	var out bytes.Buffer
	code := Run([]string{"init"}, strings.NewReader(script), &out, &out)
	if code != 0 {
		t.Fatalf("code %d\n%s", code, out.String())
	}
	cfg, err := config.LoadFrom(cfgPath, func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Channels.Slack.Enabled || cfg.Channels.Slack.Channel != "D99" ||
		!cfg.Channels.Telegram.Enabled || cfg.Channels.Telegram.ChatID != "42" || cfg.General.ContentLevel != "full" {
		t.Errorf("config: %+v", cfg)
	}
	if be.m[secrets.KeySlackBotToken] != "xoxb-wizard-token-9999" || be.m[secrets.KeyTelegramBotToken] == "" {
		t.Errorf("secrets not stored: %v", be.m)
	}
	raw, _ := os.ReadFile(cfgPath)
	if strings.Contains(string(raw), "xoxb") {
		t.Error("secret written to config")
	}
	if strings.Contains(out.String(), "xoxb-wizard-token-9999") {
		t.Error("wizard printed the raw token")
	}
	if !strings.Contains(out.String(), "@hb_bot") || !strings.Contains(out.String(), "✓ slack: test alert sent") {
		t.Errorf("output:\n%s", out.String())
	}
	if len(f.slack) != 1 || len(f.tg) != 1 {
		t.Errorf("test alerts: slack=%d tg=%d", len(f.slack), len(f.tg))
	}
}

func TestInitWebhookKeychainUnavailable(t *testing.T) {
	setup(t, "")
	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	t.Setenv("HOOKBELL_CONFIG", cfgPath)
	be := &fakeBackend{fail: true}
	secretStore = func() *secrets.Store { return secrets.NewWith(be, func(string) string { return "" }) }
	script := strings.Join([]string{
		"slack", "webhook", "http://bad", "https://hooks.slack.com/services/T/B/X",
		"", "", "n", "y",
	}, "\n") + "\n"
	var out bytes.Buffer
	if code := Run([]string{"init"}, strings.NewReader(script), &out, &out); code != 0 {
		t.Fatalf("code %d\n%s", code, out.String())
	}
	s := out.String()
	if !strings.Contains(s, "HOOKBELL_SLACK_WEBHOOK_URL") || !strings.Contains(s, "Skipping the test") {
		t.Errorf("output:\n%s", s)
	}
	if strings.Contains(s, "T/B/X") {
		t.Error("webhook URL printed")
	}
	if _, err := os.Stat(cfgPath); err != nil {
		t.Error("config not written")
	}
}

func TestInitDeclineOverwrite(t *testing.T) {
	setup(t, "") // config exists
	var out bytes.Buffer
	if code := Run([]string{"init"}, strings.NewReader("n\n"), &out, &out); code != 0 || !strings.Contains(out.String(), "Keeping") {
		t.Fatalf("%d %s", code, out.String())
	}
}

func TestInitKeepsFileCABundleNotEnv(t *testing.T) {
	setup(t, "")
	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(cfgPath, []byte("[general]\nenv_overrides = true\nca_bundle = 'file-ca.pem'\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOOKBELL_CONFIG", cfgPath)
	t.Setenv("HOOKBELL_CA_BUNDLE", "")
	t.Setenv("NODE_EXTRA_CA_CERTS", "")
	be := &fakeBackend{}
	secretStore = func() *secrets.Store { return secrets.NewWith(be, func(string) string { return "" }) }
	// The file bundle does not exist, so init's own client would fail: use an
	// env bundle for the session instead; it must not reach the file.
	_, caPEM := selfSignedTLSServer(t, nil)
	envPEM := filepath.Join(t.TempDir(), "env.pem")
	if err := os.WriteFile(envPEM, caPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOOKBELL_CA_BUNDLE", envPEM)
	script := strings.Join([]string{"y", "slack", "webhook", "https://hooks.slack.com/services/T/B/X", "", "", "n", "n"}, "\n") + "\n"
	var out bytes.Buffer
	if code := Run([]string{"init"}, strings.NewReader(script), &out, &out); code != 0 {
		t.Fatalf("code %d\n%s", code, out.String())
	}
	file := config.LoadFileOnly(cfgPath)
	if file.General.CABundle != "file-ca.pem" {
		t.Errorf("ca_bundle in file = %q, want the file's own value", file.General.CABundle)
	}
}

func TestInitReflectsOnlyThisRunsChoices(t *testing.T) {
	setup(t, "")
	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	old := "[general]\nenv_overrides = true\nca_bundle = 'keep.pem'\ncontent_level = \"full\"\n[channels.telegram]\nenabled = true\nchat_id = \"1\"\ncontent_level = \"full\"\n"
	if err := os.WriteFile(cfgPath, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOOKBELL_CONFIG", cfgPath)
	t.Setenv("HOOKBELL_CA_BUNDLE", "")
	t.Setenv("NODE_EXTRA_CA_CERTS", "")
	be := &fakeBackend{}
	secretStore = func() *secrets.Store { return secrets.NewWith(be, func(string) string { return "" }) }
	_, caPEM := selfSignedTLSServer(t, nil)
	envPEM := filepath.Join(t.TempDir(), "env.pem")
	if err := os.WriteFile(envPEM, caPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOOKBELL_CA_BUNDLE", envPEM)
	script := strings.Join([]string{"y", "slack", "webhook", "https://hooks.slack.com/services/T/B/X", "minimal", "", "n", "n"}, "\n") + "\n"
	var out bytes.Buffer
	if code := Run([]string{"init"}, strings.NewReader(script), &out, &out); code != 0 {
		t.Fatalf("code %d\n%s", code, out.String())
	}
	got := config.LoadFileOnly(cfgPath)
	if got.Channels.Telegram.Enabled || got.Channels.Telegram.ContentLevel != "" || got.Channels.Slack.ContentLevel != "" {
		t.Errorf("telegram=%+v slack=%+v", got.Channels.Telegram, got.Channels.Slack)
	}
	if !got.Channels.Slack.Enabled || got.General.ContentLevel != "minimal" || got.General.CABundle != "keep.pem" {
		t.Errorf("config: %+v", got)
	}
}

func TestInitKeepsTelegramLevelAndWarnsForReplies(t *testing.T) {
	for _, tc := range []struct {
		name, level string
		wantWarn    bool
		wantLevel   string
	}{
		{"minimal override kept, warns", "minimal", true, "minimal"},
		{"full override kept, no warning", "full", false, "full"},
		{"no override, summary general warns", "", true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setup(t, "")
			cfgPath := filepath.Join(t.TempDir(), "config.toml")
			old := "[replies]\nenabled = true\n[channels.telegram]\nenabled = true\nchat_id = \"42\"\n"
			if tc.level != "" {
				old += "content_level = \"" + tc.level + "\"\n"
			}
			if err := os.WriteFile(cfgPath, []byte(old), 0o600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOOKBELL_CONFIG", cfgPath)
			t.Setenv("HOOKBELL_TELEGRAM_BOT_TOKEN", "")
			be := &fakeBackend{}
			secretStore = func() *secrets.Store { return secrets.NewWith(be, func(string) string { return "" }) }
			telegramDiscoverTimeout = 5 * time.Second
			script := strings.Join([]string{"y", "telegram", "123456:WIZARDtokenABCdef", "y", "summary", "", "n", "n"}, "\n") + "\n"
			var out bytes.Buffer
			if code := Run([]string{"init"}, strings.NewReader(script), &out, &out); code != 0 {
				t.Fatalf("code %d\n%s", code, out.String())
			}
			got := config.LoadFileOnly(cfgPath)
			if got.Channels.Telegram.ContentLevel != tc.wantLevel || !got.Replies.Enabled {
				t.Errorf("telegram=%+v replies=%+v", got.Channels.Telegram, got.Replies)
			}
			if has := strings.Contains(out.String(), `needs content_level = "full"`); has != tc.wantWarn {
				t.Errorf("warning present = %v, want %v\n%s", has, tc.wantWarn, out.String())
			}
		})
	}
}
