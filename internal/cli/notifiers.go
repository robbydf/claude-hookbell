package cli

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/robbydf/claude-hookbell/internal/channel"
	"github.com/robbydf/claude-hookbell/internal/channel/slack"
	"github.com/robbydf/claude-hookbell/internal/channel/telegram"
	"github.com/robbydf/claude-hookbell/internal/config"
	"github.com/robbydf/claude-hookbell/internal/event"
	"github.com/robbydf/claude-hookbell/internal/httpx"
	"github.com/robbydf/claude-hookbell/internal/logx"
	"github.com/robbydf/claude-hookbell/internal/secrets"
)

// enabledChannels lists the enabled channel names in a stable order.
func enabledChannels(cfg config.Config) []string {
	var out []string
	if cfg.Channels.Slack.Enabled {
		out = append(out, "slack")
	}
	if cfg.Channels.Telegram.Enabled {
		out = append(out, "telegram")
	}
	return out
}

func secretErr(key string, err error) error {
	if errors.Is(err, secrets.ErrNotFound) {
		return fmt.Errorf("secret not found: run `hookbell init` or set %s", secrets.EnvName(key))
	}
	return err
}

// buildNotifier creates the notifier for a channel name from cfg and the
// secret store, whether or not the channel is enabled.
func buildNotifier(cfg config.Config, name string, store *secrets.Store, hc *http.Client) (channel.Notifier, error) {
	switch name {
	case "slack":
		if cfg.Channels.Slack.Mode == "webhook" {
			u, _, err := store.Get(secrets.KeySlackWebhookURL)
			if err != nil {
				return nil, secretErr(secrets.KeySlackWebhookURL, err)
			}
			if err := httpx.ValidateWebhookURL(u); err != nil {
				return nil, fmt.Errorf("slack webhook URL: %w", err)
			}
			return slack.NewWebhook(u, slackOptsWith(hc)...), nil
		}
		tok, _, err := store.Get(secrets.KeySlackBotToken)
		if err != nil {
			return nil, secretErr(secrets.KeySlackBotToken, err)
		}
		if cfg.Channels.Slack.Channel == "" {
			return nil, errors.New("channels.slack.channel is not set")
		}
		return slack.NewBot(tok, cfg.Channels.Slack.Channel, slackOptsWith(hc)...), nil
	case "telegram":
		return buildTelegram(cfg, store, hc)
	}
	return nil, fmt.Errorf("unknown channel %q", name)
}

// buildTelegram creates the Telegram notifier (also used for replies, which
// need its concrete type).
func buildTelegram(cfg config.Config, store *secrets.Store, hc *http.Client) (*telegram.Notifier, error) {
	tok, _, err := store.Get(secrets.KeyTelegramBotToken)
	if err != nil {
		return nil, secretErr(secrets.KeyTelegramBotToken, err)
	}
	if cfg.Channels.Telegram.ChatID == "" {
		return nil, errors.New("channels.telegram.chat_id is not set")
	}
	return telegram.New(tok, string(cfg.Channels.Telegram.ChatID), telegramOptsWith(hc)...), nil
}

// sendResult is the outcome of sending to one channel.
type sendResult struct {
	Name     string
	Ref      channel.MessageRef
	Err      error
	Attempts int // sends made, including retries
}

// sendAll sends a to every named channel concurrently, each bounded by the
// configured HTTP timeout, with a single attempt (no retries). Channels that
// cannot be built yield an error result. It serves `hookbell test` and the
// respond hook, which must stay synchronous and latency-sensitive.
func sendAll(ctx context.Context, cfg config.Config, a event.Alert, names []string, hc *http.Client) []sendResult {
	return sendAllRetry(ctx, cfg, a, names, hc, channel.RetryPolicy{}, nil)
}

// sendAllRetry is sendAll with a retry policy. Each channel runs in its own
// goroutine and retries (and sleeps) on its own, so one channel's backoff never
// delays the other. pol.Attempt is set from the configured HTTP timeout when
// zero; onRetry may be nil. Only the detached delivery passes a policy with Retries > 0.
// retryLogger is told about each retry about to happen on a channel.
type retryLogger func(channel string, attempt int, wait time.Duration, err error)

func sendAllRetry(ctx context.Context, cfg config.Config, a event.Alert, names []string, hc *http.Client, pol channel.RetryPolicy, onRetry retryLogger) []sendResult {
	if pol.Attempt == 0 {
		pol.Attempt = cfg.General.HTTPTimeout.D()
	}
	store := secretStore()
	results := make([]sendResult, len(names))
	var wg sync.WaitGroup
	for i, name := range names {
		results[i].Name = name
		n, err := buildNotifier(cfg, name, store, hc)
		if err != nil {
			results[i].Err = err
			continue
		}
		lvl, err := channel.ParseLevel(cfg.LevelFor(name))
		if err != nil {
			lvl = channel.LevelMinimal
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() {
				if p := recover(); p != nil {
					results[i].Err = fmt.Errorf("panic sending to %s: %v", names[i], p)
				}
			}()
			p := pol
			if onRetry != nil {
				p.OnRetry = func(attempt int, wait time.Duration, err error) { onRetry(names[i], attempt, wait, err) }
			}
			var ref channel.MessageRef
			results[i].Attempts, results[i].Err = p.Do(ctx, func(actx context.Context) error {
				var serr error
				ref, serr = n.Send(actx, a, lvl)
				return serr
			})
			if results[i].Err == nil {
				results[i].Ref = ref
			}
		}()
	}
	wg.Wait()
	return results
}

func cleanText(err error) string { return strings.TrimSpace(logx.Redact(err.Error())) }

func slackOptsWith(hc *http.Client) []slack.Option {
	return append(slackOpts(), slack.WithHTTPClient(hc))
}

func telegramOptsWith(hc *http.Client) []telegram.Option {
	return append(telegramOpts(), telegram.WithHTTPClient(hc))
}

// newHTTPClient builds the one HTTP client used by every notifier in this
// process, honouring the configured CA bundle. An inherited
// NODE_EXTRA_CA_CERTS that cannot be loaded is reported through warn and the
// system trust store is used instead (as Node does); an explicit bundle that
// cannot be loaded is an error.
func newHTTPClient(cfg config.Config, warn func(msg string)) (*http.Client, error) {
	path, src, explicit := httpx.ResolveCABundle(cfg.General.CABundle, os.Getenv)
	timeout := cfg.General.HTTPTimeout.D()
	if refused := httpx.CABundleRefused(cfg.General.CABundle, os.Getenv); refused != "" && warn != nil {
		warn(fmt.Sprintf("ignoring CA bundle %s inside the project; using the system trust store", refused))
	}
	hc, err := httpx.NewClient(path, timeout)
	if err != nil && !explicit && path != "" {
		if warn != nil {
			warn(fmt.Sprintf("ignoring %s=%s, using the system trust store: %s", src, path, cleanText(err)))
		}
		return httpx.NewClient("", timeout)
	}
	return hc, err
}
