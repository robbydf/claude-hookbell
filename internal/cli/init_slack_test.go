package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/robbydf/claude-hookbell/internal/channel/slack/slacktest"
	"github.com/robbydf/claude-hookbell/internal/config"
	"github.com/robbydf/claude-hookbell/internal/secrets"
)

// initSlack runs the wizard against the fake Slack with a fresh config path.
func initSlack(t *testing.T, be *fakeBackend, script []string) (string, string, int) {
	t.Helper()
	setup(t, "")
	sl := slacktest.New(t)
	t.Setenv("HOOKBELL_SLACK_API_URL", sl.URL())
	cfgPath := filepath.Join(t.TempDir(), "new", "config.toml")
	t.Setenv("HOOKBELL_CONFIG", cfgPath)
	t.Setenv("HOOKBELL_SLACK_BOT_TOKEN", "")
	t.Setenv("HOOKBELL_SLACK_APP_TOKEN", "")
	secretStore = func() *secrets.Store { return secrets.NewWith(be, func(string) string { return "" }) }
	var out bytes.Buffer
	code := Run([]string{"init"}, strings.NewReader(strings.Join(script, "\n")+"\n"), &out, &out)
	return cfgPath, out.String(), code
}

func TestInitSlackRepliesInDM(t *testing.T) {
	be := &fakeBackend{}
	cfgPath, out, code := initSlack(t, be, []string{
		"slack", "bot", slacktest.BotToken, "dm", "U123",
		"y", slacktest.AppToken,
		"full", "", "n", "n",
	})
	if code != 0 {
		t.Fatalf("code %d\n%s", code, out)
	}
	cfg, err := config.LoadFrom(cfgPath, func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Replies.Enabled || !cfg.SlackRepliesActive() || cfg.Channels.Slack.Channel != "D99" ||
		len(cfg.AllowedSlackUsers()) != 1 || cfg.AllowedSlackUsers()[0] != "U123" {
		t.Errorf("config: %+v replies %+v", cfg.Channels.Slack, cfg.Replies)
	}
	if be.m[secrets.KeySlackAppToken] != slacktest.AppToken || be.m[secrets.KeySlackBotToken] != slacktest.BotToken {
		t.Errorf("secrets: %v", be.m)
	}
	raw, _ := os.ReadFile(cfgPath)
	if strings.Contains(string(raw), "xapp") || strings.Contains(string(raw), "xoxb") {
		t.Errorf("secret written to the config:\n%s", raw)
	}
	if strings.Contains(out, slacktest.AppToken) {
		t.Error("wizard printed the raw app token")
	}
	for _, want := range []string{"connections:write", "Socket Mode", "Slack accepted the app-level token", "allowed to answer from Slack: U123"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	if strings.Contains(out, `needs content_level = "full" for Slack`) {
		t.Errorf("warned although the level is full:\n%s", out)
	}
}

func TestInitSlackRepliesInChannelAsksForUsers(t *testing.T) {
	be := &fakeBackend{}
	cfgPath, out, code := initSlack(t, be, []string{
		"slack", "bot", slacktest.BotToken, "channel", "C0123ABC",
		"y", slacktest.AppToken, "alice", "U5, W7, bob",
		"summary", "", "n", "n",
	})
	if code != 0 {
		t.Fatalf("code %d\n%s", code, out)
	}
	cfg := config.LoadFileOnly(cfgPath)
	if !cfg.Replies.Enabled || cfg.Channels.Slack.Channel != "C0123ABC" ||
		strings.Join(cfg.AllowedSlackUsers(), ",") != "U5,W7" {
		t.Errorf("config: %+v", cfg.Channels.Slack)
	}
	if !strings.Contains(out, `"alice" is not a member ID`) || !strings.Contains(out, `"bob" is not a member ID`) {
		t.Errorf("invalid IDs not reported:\n%s", out)
	}
	if !strings.Contains(out, `needs content_level = "full" for Slack`) {
		t.Errorf("no warning for the summary level:\n%s", out)
	}
}

func TestInitSlackRepliesTokenChecks(t *testing.T) {
	be := &fakeBackend{}
	cfgPath, out, code := initSlack(t, be, []string{
		"slack", "bot", slacktest.BotToken, "dm", "U123",
		"y",
		slacktest.BotToken,  // wrong kind: refused by prefix
		"xapp-1-wrong", "n", // rejected by Slack, not saved anyway
		"xapp-1-wrong2", "y", // rejected, saved anyway
		"full", "", "n", "n",
	})
	if code != 0 {
		t.Fatalf("code %d\n%s", code, out)
	}
	if got := be.m[secrets.KeySlackAppToken]; got != "xapp-1-wrong2" {
		t.Errorf("stored app token %q", got)
	}
	for _, want := range []string{"That is not an app-level token", "invalid_auth", "Slack rejected the app-level token", "Save it anyway?"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	if !config.LoadFileOnly(cfgPath).Replies.Enabled {
		t.Error("replies not enabled")
	}
}

func TestInitSlackRepliesDeclinedOrSkipped(t *testing.T) {
	for _, tc := range []struct {
		name string
		mid  []string
	}{
		{"declined", []string{"n"}},
		{"skipped with an empty token", []string{"y", ""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			be := &fakeBackend{}
			script := append([]string{"slack", "bot", slacktest.BotToken, "dm", "U123"}, tc.mid...)
			script = append(script, "full", "", "n", "n")
			cfgPath, out, code := initSlack(t, be, script)
			if code != 0 {
				t.Fatalf("code %d\n%s", code, out)
			}
			cfg := config.LoadFileOnly(cfgPath)
			if cfg.Replies.Enabled || len(cfg.Channels.Slack.AllowedUserIDs) != 0 {
				t.Errorf("config: %+v %+v", cfg.Replies, cfg.Channels.Slack)
			}
			if _, has := be.m[secrets.KeySlackAppToken]; has {
				t.Error("app token stored")
			}
		})
	}
}

func TestInitSlackWebhookAsksNothingAboutReplies(t *testing.T) {
	be := &fakeBackend{}
	_, out, code := initSlack(t, be, []string{"slack", "webhook", "https://hooks.slack.com/services/T/B/X", "full", "", "n", "n"})
	if code != 0 || strings.Contains(out, "phone replies") {
		t.Errorf("code %d\n%s", code, out)
	}
}

func TestInitSlackRepliesKeychainUnavailable(t *testing.T) {
	be := &fakeBackend{fail: true}
	_, out, code := initSlack(t, be, []string{
		"slack", "bot", slacktest.BotToken, "dm", "U123", "y", slacktest.AppToken, "full", "", "n", "n",
	})
	if code != 0 || !strings.Contains(out, "HOOKBELL_SLACK_APP_TOKEN") || strings.Contains(out, slacktest.AppToken) {
		t.Errorf("code %d\n%s", code, out)
	}
}

func TestInitClearsOldSlackAllowedUsers(t *testing.T) {
	be := &fakeBackend{}
	setup(t, "")
	sl := slacktest.New(t)
	t.Setenv("HOOKBELL_SLACK_API_URL", sl.URL())
	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	old := "[channels.slack]\nenabled = true\nmode = \"bot\"\nchannel = \"C0OLD\"\nallowed_user_ids = [\"UOLD\"]\n[replies]\nenabled = true\n"
	if err := os.WriteFile(cfgPath, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOOKBELL_CONFIG", cfgPath)
	t.Setenv("HOOKBELL_SLACK_BOT_TOKEN", "")
	secretStore = func() *secrets.Store { return secrets.NewWith(be, func(string) string { return "" }) }
	script := strings.Join([]string{"y", "slack", "bot", slacktest.BotToken, "dm", "U123", "n", "full", "", "n", "n"}, "\n") + "\n"
	var out bytes.Buffer
	if code := Run([]string{"init"}, strings.NewReader(script), &out, &out); code != 0 {
		t.Fatalf("code %d\n%s", code, out.String())
	}
	if got := config.LoadFileOnly(cfgPath).Channels.Slack.AllowedUserIDs; len(got) != 0 {
		t.Errorf("an old allowed user outlived the new DM: %v", got)
	}
}

func TestInitSlackChannelRejectsNamesAndReprompts(t *testing.T) {
	be := &fakeBackend{}
	cfgPath, out, code := initSlack(t, be, []string{
		"slack", "bot", slacktest.BotToken, "channel", "#general", "C0123ABC",
		"y", slacktest.AppToken, "U5",
		"summary", "", "n", "n",
	})
	if code != 0 {
		t.Fatalf("code %d\n%s", code, out)
	}
	if !strings.Contains(out, `"#general" is not a channel ID`) || !strings.Contains(out, "C... or G...") {
		t.Errorf("no hint:\n%s", out)
	}
	if cfg := config.LoadFileOnly(cfgPath); cfg.Channels.Slack.Channel != "C0123ABC" {
		t.Errorf("channel %q", cfg.Channels.Slack.Channel)
	}
	if n := strings.Count(out, "Replies enabled"); n != 1 {
		t.Errorf("Replies enabled printed %d times", n)
	}
}
