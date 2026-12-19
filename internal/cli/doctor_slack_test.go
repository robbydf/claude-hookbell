package cli

import (
	"strings"
	"testing"

	"github.com/robbydf/claude-hookbell/internal/channel/slack/slacktest"
)

func TestDoctorSlackReplies(t *testing.T) {
	good := func(t *testing.T) string { return installedSettings(t) }
	base := map[string]string{
		"HOOKBELL_SLACK_BOT_TOKEN":        slacktest.BotToken,
		"HOOKBELL_SLACK_APP_TOKEN":        slacktest.AppToken,
		"HOOKBELL_SLACK_ALLOWED_USER_IDS": "U1",
		"HOOKBELL_TELEGRAM_ENABLED":       "false",
	}
	with := func(kv ...string) map[string]string {
		m := map[string]string{}
		for k, v := range base {
			m[k] = v
		}
		for i := 0; i < len(kv); i += 2 {
			m[kv[i]] = kv[i+1]
		}
		return m
	}
	tests := []struct {
		name     string
		env      map[string]string
		fake     func(*slacktest.Server)
		wantExit int
		want     []string
		notWant  []string
	}{
		{name: "fully configured", env: with("HOOKBELL_SLACK_CONTENT_LEVEL", "full"),
			want: []string{"replies: enabled", "Slack member IDs allowed to answer: U1", "slack app-level token: present (from env HOOKBELL_SLACK_APP_TOKEN, not the keychain) xapp…",
				"apps.connections.open succeeded", "Interactivity and Socket Mode", "PermissionRequest hook installed (not async)"},
			notWant: []string{"✗", "! replies", slacktest.AppToken, "TICKETSECRET"}},
		{name: "summary level warns", env: with("HOOKBELL_SLACK_CONTENT_LEVEL", "summary"),
			want: []string{"! replies: the slack content level is summary", "phone approval is disabled", `content_level = "full" for Slack`}},
		{name: "not set up for replies", env: with("HOOKBELL_SLACK_APP_TOKEN", "", "HOOKBELL_SLACK_ALLOWED_USER_IDS", ""),
			want:    []string{"Slack is not set up for replies", "no channel is set up for them"},
			notWant: []string{"✗ replies", "✗ slack"}},
		{name: "channel without allowed users", env: with("HOOKBELL_SLACK_ALLOWED_USER_IDS", ""), wantExit: 1,
			want: []string{"✗ replies: channel C1 is a channel and channels.slack.allowed_user_ids is empty: Slack replies are off"}},
		{name: "DM without allowed users", env: with("HOOKBELL_SLACK_ALLOWED_USER_IDS", "", "HOOKBELL_SLACK_CHANNEL", "D0123"), wantExit: 1,
			want: []string{"✗ replies: channels.slack.allowed_user_ids is empty: Slack replies are off (add your Slack member ID"}},
		{name: "only invalid allowed users", env: with("HOOKBELL_SLACK_ALLOWED_USER_IDS", "alice,123"), wantExit: 1,
			want: []string{`✗ config`, `channels.slack.allowed_user_ids: "alice" is not a Slack member ID`}},
		{name: "allowed users but no app token", env: with("HOOKBELL_SLACK_APP_TOKEN", ""), wantExit: 1,
			fake:    func(s *slacktest.Server) { s.Scopes = "chat:write" },
			want:    []string{"✗ slack app-level token: not set", "HOOKBELL_SLACK_APP_TOKEN", "Slack replies are off"},
			notWant: []string{"free-text answers"}},
		{name: "channel name instead of ID", env: with("HOOKBELL_SLACK_CHANNEL", "#general"), wantExit: 1,
			want: []string{"✗ replies: channels.slack.channel \"#general\" is not a channel ID"}},
		{name: "bot token used as app token", env: with("HOOKBELL_SLACK_APP_TOKEN", slacktest.BotToken), wantExit: 1,
			want:    []string{"✗ replies: slack apps.connections.open", "not_allowed_token_type", "not an app-level token", "connections:write", "does not start with xapp-"},
			notWant: []string{slacktest.BotToken + "\n"}},
		{name: "rejected app token", env: with("HOOKBELL_SLACK_APP_TOKEN", "xapp-1-wrong"), wantExit: 1,
			want: []string{"✗ replies: slack apps.connections.open", "invalid_auth", "Slack rejected the app-level token"}},
		{name: "missing scope", env: base, fake: func(s *slacktest.Server) { s.OpenError = "missing_scope" }, wantExit: 1,
			want: []string{"missing_scope", "lacks the connections:write scope"}},
		{name: "socket URL outside slack.com", env: base, fake: func(s *slacktest.Server) { s.OpenURL = "wss://attacker.example/ws" }, wantExit: 1,
			want: []string{"✗ replies: slack apps.connections.open", "refusing to connect"}},
		{name: "webhook mode", env: with("HOOKBELL_SLACK_MODE", "webhook", "HOOKBELL_SLACK_WEBHOOK_URL", "https://hooks.slack.com/services/T/B/X"),
			want:    []string{"! replies: Slack is in webhook mode, which is send-only", "no channel is set up for them"},
			notWant: []string{"slack app-level token", "T/B/X"}},
		{name: "slack disabled", env: with("HOOKBELL_SLACK_ENABLED", "false"),
			want: []string{"replies are enabled but neither Telegram nor Slack"}, notWant: []string{"slack app-level token"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			sl := slacktest.New(t)
			if tc.fake != nil {
				tc.fake(sl)
			}
			env := map[string]string{"HOOKBELL_SLACK_API_URL": sl.URL()}
			for k, v := range tc.env {
				env[k] = v
			}
			code, out := doctorReplyRun(t, repliesOn, good(t), env)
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
			if strings.Contains(out, slacktest.AppToken) {
				t.Error("doctor printed the app token")
			}
		})
	}
}

func TestDoctorRepliesDisabledMentionsBothChannels(t *testing.T) {
	_, out := doctorReplyRun(t, "", installedSettings(t), nil)
	if !strings.Contains(out, "replies: disabled (set replies.enabled = true for phone answers via Telegram or Slack)") {
		t.Errorf("%s", out)
	}
}

func TestDoctorBothChannelsReplies(t *testing.T) {
	sl := slacktest.New(t)
	code, out := doctorReplyRun(t, repliesOn, installedSettings(t), map[string]string{
		"HOOKBELL_SLACK_API_URL": sl.URL(), "HOOKBELL_SLACK_BOT_TOKEN": slacktest.BotToken,
		"HOOKBELL_SLACK_APP_TOKEN": slacktest.AppToken, "HOOKBELL_SLACK_ALLOWED_USER_IDS": "U1",
		"HOOKBELL_SLACK_CONTENT_LEVEL": "full", "HOOKBELL_TELEGRAM_CONTENT_LEVEL": "full",
	})
	for _, w := range []string{"Telegram user IDs allowed to answer: 42", "Slack member IDs allowed to answer: U1", "PermissionRequest hook installed"} {
		if !strings.Contains(out, w) {
			t.Errorf("missing %q in\n%s", w, out)
		}
	}
	if code != 0 {
		t.Errorf("exit %d\n%s", code, out)
	}
}

func TestDoctorSlackFreeTextScopes(t *testing.T) {
	env := func(sl *slacktest.Server) map[string]string {
		return map[string]string{
			"HOOKBELL_SLACK_API_URL":          sl.URL(),
			"HOOKBELL_SLACK_BOT_TOKEN":        slacktest.BotToken,
			"HOOKBELL_SLACK_APP_TOKEN":        slacktest.AppToken,
			"HOOKBELL_SLACK_ALLOWED_USER_IDS": "U1",
			"HOOKBELL_TELEGRAM_ENABLED":       "false",
		}
	}
	const wantMsg = "replies: Slack free-text answers need scopes channels:history and bot events message.channels, message.groups, message.im, message.mpim; update the app manifest (docs/replies.md#slack-replies) and reinstall"
	t.Run("missing", func(t *testing.T) {
		sl := slacktest.New(t)
		sl.Scopes = "chat:write,im:write"
		_, out := doctorReplyRun(t, repliesOn, installedSettings(t), env(sl))
		if !strings.Contains(out, "! "+wantMsg) {
			t.Errorf("warning missing in\n%s", out)
		}
	})
	t.Run("present", func(t *testing.T) {
		sl := slacktest.New(t)
		sl.Scopes = "chat:write,channels:history"
		_, out := doctorReplyRun(t, repliesOn, installedSettings(t), env(sl))
		if strings.Contains(out, "free-text answers") {
			t.Errorf("unexpected warning in\n%s", out)
		}
	})
}
