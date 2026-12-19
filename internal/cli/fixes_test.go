package cli

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/robbydf/claude-hookbell/internal/config"
	"github.com/robbydf/claude-hookbell/internal/event"
	"github.com/robbydf/claude-hookbell/internal/state"
)

// A non-numeric chat_id cannot receive replies. It must not switch the legacy
// alerts off, nor mark the respond hook as seen.
func TestNonNumericChatIDKeepsLegacyAlerts(t *testing.T) {
	f := setup(t, repliesOn)
	t.Setenv("HOOKBELL_TELEGRAM_CHAT_ID", "@mychannel")
	t.Setenv("HOOKBELL_TELEGRAM_ALLOWED_USER_IDS", "42")
	t.Setenv("HOOKBELL_MIN_TASK_DURATION", "0s")
	newReplyTG(t)
	fastReplies(t)

	if code, out := respondRun(t, permReq("Bash", bashReq)); code != 0 || out != "" {
		t.Fatalf("respond: code=%d out=%q", code, out)
	}
	if st, _ := state.OpenDefault().Read(); !st.RespondSeen.IsZero() {
		t.Errorf("RespondSeen written although replies cannot work: %v", st.RespondSeen)
	}
	if code, out := hook(t, "permission", permIn); code != 0 || out != "" {
		t.Fatalf("permission: code=%d out=%q", code, out)
	}
	if len(f.slack) != 1 {
		t.Errorf("legacy permission alert suppressed: slack=%d", len(f.slack))
	}
}

func TestDoctorWarnsNonNumericChatIDWithAllowedUsers(t *testing.T) {
	_, out := doctorReplyRun(t, repliesOn, installedSettings(t), map[string]string{
		"HOOKBELL_TELEGRAM_CHAT_ID": "@mychannel", "HOOKBELL_TELEGRAM_ALLOWED_USER_IDS": "42"})
	if !strings.Contains(out, "not a numeric chat ID") {
		t.Errorf("no warning in\n%s", out)
	}
}

func TestRepliesActiveNeedsNumericChatID(t *testing.T) {
	cfg := config.Defaults()
	cfg.Replies.Enabled = true
	cfg.Channels.Telegram.Enabled = true
	cfg.Channels.Telegram.AllowedUserIDs = config.UserIDs{"42"}
	cfg.Channels.Telegram.ChatID = "@mychannel"
	if cfg.RepliesActive() {
		t.Error("active with a non-numeric chat_id")
	}
	cfg.Channels.Telegram.ChatID = "42"
	if !cfg.RepliesActive() {
		t.Error("not active with a numeric chat_id")
	}
}

// A panic in the goroutine that alerts the other channels must not escape.
func TestRespondSurvivesPanicInOtherChannels(t *testing.T) {
	setup(t, repliesOn)
	tg := newReplyTG(t)
	fastReplies(t)
	old := sendOthers
	sendOthers = func(context.Context, config.Config, event.Alert, []string, *http.Client) []sendResult {
		panic("boom")
	}
	t.Cleanup(func() { sendOthers = old })
	// Not answerable on the phone (repeated question text), so nothing waits.
	single := `{"questions":[{"question":"A?","options":[{"label":"x"}]},{"question":"A?","options":[{"label":"x"}]}]}`
	code, out := respondRun(t, permReq("AskUserQuestion", single))
	if code != 0 || out != "" {
		t.Fatalf("code=%d out=%q", code, out)
	}
	if tg.sentCount() != 1 {
		t.Errorf("telegram sent %d", tg.sentCount())
	}
}

// Telegram's own "message is too long" is handled like our fit check: retry
// with the deny-only message.
func TestRespondRetriesOnTelegramTooLong(t *testing.T) {
	setup(t, repliesOn)
	tg := newReplyTG(t)
	fastReplies(t)
	tg.rejectLong = 1
	tg.autoTap = func(d []string) string {
		if len(d) != 1 || !strings.HasSuffix(d[0], ":d") {
			t.Errorf("fallback buttons: %v", d)
		}
		return d[0]
	}
	code, out := respondRun(t, permReq("Bash", bashReq))
	if code != 0 {
		t.Fatalf("code=%d", code)
	}
	if tg.sentCount() != 2 {
		t.Fatalf("sent %d", tg.sentCount())
	}
	if !strings.Contains(out, `"deny"`) || !strings.Contains(tg.sent[1]["text"].(string), "Too long to review") {
		t.Errorf("out=%s text=%v", out, tg.sent[1]["text"])
	}
}
