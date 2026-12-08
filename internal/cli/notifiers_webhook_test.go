package cli

import (
	"net/http"
	"strings"
	"testing"

	"github.com/robbydf/claude-hookbell/internal/config"
	"github.com/robbydf/claude-hookbell/internal/secrets"
)

func TestBuildNotifierRejectsBadSlackWebhook(t *testing.T) {
	cfg := config.Defaults()
	cfg.Channels.Slack.Mode = "webhook"
	for _, u := range []string{"https://evil.com/services/T/B/SECRET", "http://hooks.slack.com/services/T/B/SECRET"} {
		store := secrets.NewWith(nil, func(k string) string {
			if k == secrets.EnvName(secrets.KeySlackWebhookURL) {
				return u
			}
			return ""
		})
		n, err := buildNotifier(cfg, "slack", store, &http.Client{})
		if err == nil || n != nil {
			t.Fatalf("%s: want error and no notifier, got %v", u, err)
		}
		if strings.Contains(err.Error(), "SECRET") {
			t.Errorf("error leaks the webhook URL: %v", err)
		}
	}
}
