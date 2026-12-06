package cli

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/robbydf/claude-hookbell/internal/config"
	"github.com/robbydf/claude-hookbell/internal/event"
	"github.com/robbydf/claude-hookbell/internal/state"
)

const testEmail = "me@example.com"

// useAccountFile points CLAUDE_CONFIG_DIR at a temp dir holding a .claude.json
// with a signed-in account.
func useAccountFile(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	body := `{"projects":{"x":{}},"oauthAccount":{"emailAddress":"` + testEmail + `","organizationUuid":"org-123"}}`
	if err := os.WriteFile(filepath.Join(dir, ".claude.json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	t.Setenv("HOOKBELL_STATE_DIR", t.TempDir())
}

func TestEnrichAlertAccount(t *testing.T) {
	useAccountFile(t)
	for mode, want := range map[string]string{"off": "", "": "", "email": testEmail, "org": "org-123"} {
		cfg := config.Defaults()
		cfg.General.ShowAccount = mode
		var a event.Alert
		enrichAlert(context.Background(), state.OpenDefault(), cfg, &a, "")
		if a.Account != want {
			t.Errorf("show_account=%q: Account=%q want %q", mode, a.Account, want)
		}
	}
}

// TestAccountFollowsPerChannelContentLevel checks, through the real send path,
// that the account reaches a channel only when that channel's own content level
// is summary or full.
func TestAccountFollowsPerChannelContentLevel(t *testing.T) {
	var mu sync.Mutex
	bodies := map[string]string{}
	handler := func(name string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			mu.Lock()
			bodies[name] += string(b)
			mu.Unlock()
			_, _ = io.WriteString(w, `{"ok":true,"channel":"C1","ts":"1.2","result":{"message_id":7}}`)
		})
	}
	slackSrv := httptest.NewServer(handler("slack"))
	defer slackSrv.Close()
	tgSrv := httptest.NewServer(handler("telegram"))
	defer tgSrv.Close()
	t.Setenv("HOOKBELL_SLACK_API_URL", slackSrv.URL)
	t.Setenv("HOOKBELL_TELEGRAM_API_URL", tgSrv.URL)
	t.Setenv("HOOKBELL_SLACK_BOT_TOKEN", "xoxb-test")
	t.Setenv("HOOKBELL_TELEGRAM_BOT_TOKEN", "1:test")

	cfg := config.Defaults()
	cfg.General.ContentLevel = "summary"
	cfg.Channels.Slack.Enabled, cfg.Channels.Slack.Mode, cfg.Channels.Slack.Channel = true, "bot", "C1"
	cfg.Channels.Telegram.Enabled, cfg.Channels.Telegram.ChatID = true, "1"
	cfg.Channels.Telegram.ContentLevel = "minimal"

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	a := event.Alert{Kind: event.KindFinished, Project: "p", Account: testEmail, Time: time.Now()}
	for _, r := range sendAll(ctx, cfg, a, []string{"slack", "telegram"}, &http.Client{}) {
		if r.Err != nil {
			t.Fatalf("%s: %v", r.Name, r.Err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if !strings.Contains(bodies["slack"], testEmail) {
		t.Errorf("slack (summary) did not get the account: %q", bodies["slack"])
	}
	if bodies["telegram"] == "" || strings.Contains(bodies["telegram"], testEmail) {
		t.Errorf("telegram (minimal) leaked the account or sent nothing: %q", bodies["telegram"])
	}
}
