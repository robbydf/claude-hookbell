// Package slack implements channel.Notifier for Slack, via a bot token
// (chat.postMessage) or an incoming webhook.
package slack

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/robbydf/claude-hookbell/internal/channel"
	"github.com/robbydf/claude-hookbell/internal/event"
	"github.com/robbydf/claude-hookbell/internal/httpx"
	"github.com/robbydf/claude-hookbell/internal/logx"
)

// DefaultBaseURL is the Slack Web API base.
const DefaultBaseURL = "https://slack.com/api"

const maxBody = 1 << 20

type config struct {
	baseURL string
	client  *http.Client
	// loopbackSocket lets the Socket Mode URL point at a loopback host (the
	// test seam that goes with a loopback API base URL override).
	loopbackSocket bool
}

// Option configures a Bot, Webhook or API.
type Option func(*config)

// WithBaseURL overrides the Web API base URL (for tests).
func WithBaseURL(u string) Option { return func(c *config) { c.baseURL = strings.TrimRight(u, "/") } }

// WithHTTPClient sets the HTTP client.
func WithHTTPClient(h *http.Client) Option { return func(c *config) { c.client = h } }

// WithLoopbackSocket accepts a loopback ws:// or wss:// Socket Mode URL from
// apps.connections.open, in addition to wss URLs under slack.com. It is for
// tests against a fake server and goes with a loopback base URL override.
func WithLoopbackSocket() Option { return func(c *config) { c.loopbackSocket = true } }

func newConfig(opts []Option) config {
	c := config{baseURL: DefaultBaseURL}
	for _, o := range opts {
		o(&c)
	}
	if c.client == nil {
		c.client = &http.Client{Timeout: 15 * time.Second, CheckRedirect: httpx.NoRedirect}
	}
	return c
}

// cleanErr converts a transport error to one without URLs/secrets.
func cleanErr(err error, secrets ...string) string {
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	return logx.Redact(err.Error(), secrets...)
}

// API is a minimal Slack Web API client.
type API struct {
	Token   string
	BaseURL string // default DefaultBaseURL
	HTTP    *http.Client

	loopbackSocket bool

	scopeMu     sync.Mutex
	scopes      []string
	scopesKnown bool
}

// NewAPI returns an API client using token (a bot token, or for
// OpenConnection an app-level token).
func NewAPI(token string, opts ...Option) *API {
	c := newConfig(opts)
	return &API{Token: token, BaseURL: c.baseURL, HTTP: c.client, loopbackSocket: c.loopbackSocket}
}

// APIError is an error response from the Web API ("ok": false). Its text never
// contains the token.
type APIError struct {
	Method string
	Code   string // Slack's error code, e.g. invalid_auth
}

func (e *APIError) Error() string { return fmt.Sprintf("slack %s: API error: %s", e.Method, e.Code) }

func (a *API) call(ctx context.Context, method string, payload any) (map[string]any, error) {
	base := a.BaseURL
	if base == "" {
		base = DefaultBaseURL
	}
	hc := a.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 15 * time.Second, CheckRedirect: httpx.NoRedirect}
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(base, "/")+"/"+method, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("slack %s: %s", method, cleanErr(err, a.Token))
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.Header.Set("Authorization", "Bearer "+a.Token)
	resp, err := hc.Do(req)
	if err != nil {
		return nil, channel.TransientIfRequest(ctx, err, fmt.Errorf("slack %s: request failed: %s", method, cleanErr(err, a.Token)))
	}
	defer func() { _ = resp.Body.Close() }()
	a.recordScopes(resp.Header)
	data, _ := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if resp.StatusCode/100 != 2 {
		return nil, httpStatusErr(resp, fmt.Errorf("slack %s: HTTP %d", method, resp.StatusCode))
	}
	var out map[string]any
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, fmt.Errorf("slack %s: invalid response", method)
	}
	if ok, _ := out["ok"].(bool); !ok {
		e, _ := out["error"].(string)
		ae := &APIError{Method: method, Code: logx.Redact(e, a.Token)}
		if e == "ratelimited" || e == "rate_limited" {
			return nil, channel.Transient(ae, 0)
		}
		return nil, ae
	}
	return out, nil
}

// recordScopes caches the granted scopes from the X-OAuth-Scopes header.
func (a *API) recordScopes(h http.Header) {
	vals, ok := h["X-Oauth-Scopes"]
	if !ok {
		return
	}
	scopes := []string{}
	for _, v := range vals {
		for _, p := range strings.Split(v, ",") {
			if p = strings.TrimSpace(p); p != "" {
				scopes = append(scopes, p)
			}
		}
	}
	a.scopeMu.Lock()
	a.scopes, a.scopesKnown = scopes, true
	a.scopeMu.Unlock()
}

// Scopes returns the scopes from the last X-OAuth-Scopes header seen by a Web
// API call; known is false before any such header. Safe for concurrent use.
func (a *API) Scopes() (scopes []string, known bool) {
	a.scopeMu.Lock()
	defer a.scopeMu.Unlock()
	if !a.scopesKnown {
		return nil, false
	}
	return append([]string{}, a.scopes...), true
}

var historyScopes = []string{"channels:history", "groups:history", "im:history", "mpim:history"}

// requiredHistory is the history scope(s) needed to read replies in the
// channel: by channel type, or all four when the type is unknown.
func requiredHistory(channelID string) []string {
	switch {
	case strings.HasPrefix(channelID, "C"):
		return historyScopes[:1]
	case strings.HasPrefix(channelID, "G"):
		return historyScopes[1:2]
	case strings.HasPrefix(channelID, "D"):
		return historyScopes[2:3]
	}
	return historyScopes
}

// MissingHistoryScopes lists the history scopes channelID needs that scopes
// lacks (all four when the channel type is unknown).
func MissingHistoryScopes(scopes []string, channelID string) []string {
	have := map[string]bool{}
	for _, s := range scopes {
		have[s] = true
	}
	var missing []string
	for _, s := range requiredHistory(channelID) {
		if !have[s] {
			missing = append(missing, s)
		}
	}
	return missing
}

// HasHistoryScope reports whether scopes let the bot read replies in channelID.
func HasHistoryScope(scopes []string, channelID string) bool {
	return len(MissingHistoryScopes(scopes, channelID)) == 0
}

// PostThread posts text as a reply in the thread of threadTS and returns the
// new message's timestamp.
func (a *API) PostThread(ctx context.Context, channelID, threadTS, text string) (ts string, err error) {
	out, err := a.call(ctx, "chat.postMessage", map[string]any{
		"channel": channelID, "thread_ts": threadTS, "text": text,
		"unfurl_links": false, "unfurl_media": false,
	})
	if err != nil {
		return "", err
	}
	return str(out, "ts"), nil
}

// EscapeMrkdwn escapes & < > so typed text can be echoed without Slack reading
// it as a link, mention or entity.
func EscapeMrkdwn(s string) string { return escaper.Replace(s) }

// httpStatusErr marks err transient for HTTP 5xx and 429 (with Slack's
// Retry-After hint); other statuses are returned unchanged.
func httpStatusErr(resp *http.Response, err error) error {
	if !channel.TransientStatus(resp.StatusCode) {
		return err
	}
	return channel.Transient(err, channel.ParseRetryAfter(resp.Header.Get("Retry-After")))
}

func str(m map[string]any, k string) string { s, _ := m[k].(string); return s }

// AuthTest validates the token and returns the bot's user ID and team name.
func (a *API) AuthTest(ctx context.Context) (userID, teamName string, err error) {
	out, err := a.call(ctx, "auth.test", map[string]any{})
	if err != nil {
		return "", "", err
	}
	return str(out, "user_id"), str(out, "team"), nil
}

// OpenDM opens (or finds) a direct message channel with userID. Requires the
// im:write scope.
func (a *API) OpenDM(ctx context.Context, userID string) (string, error) {
	out, err := a.call(ctx, "conversations.open", map[string]any{"users": userID})
	if err != nil {
		return "", err
	}
	ch, _ := out["channel"].(map[string]any)
	id := str(ch, "id")
	if id == "" {
		return "", errors.New("slack conversations.open: no channel in response")
	}
	return id, nil
}

// PostMessage posts text (mrkdwn) with fallback as the notification text.
func (a *API) PostMessage(ctx context.Context, channelID, text, fallback string) (channel.MessageRef, error) {
	return a.PostBlocks(ctx, channelID, []any{map[string]any{"type": "section", "text": map[string]any{"type": "mrkdwn", "text": text}}}, fallback)
}

// PostBlocks posts a Block Kit message with fallback as the notification text.
func (a *API) PostBlocks(ctx context.Context, channelID string, blocks any, fallback string) (channel.MessageRef, error) {
	out, err := a.call(ctx, "chat.postMessage", map[string]any{
		"channel":      channelID,
		"text":         fallback,
		"blocks":       blocks,
		"unfurl_links": false,
		"unfurl_media": false,
	})
	if err != nil {
		return channel.MessageRef{}, err
	}
	ch := str(out, "channel")
	if ch == "" {
		ch = channelID
	}
	return channel.MessageRef{Channel: "slack", ChatID: ch, MessageID: str(out, "ts")}, nil
}

// UpdateMessage replaces the blocks and fallback text of a message the bot sent.
func (a *API) UpdateMessage(ctx context.Context, channelID, ts string, blocks json.RawMessage, fallback string) error {
	_, err := a.call(ctx, "chat.update", map[string]any{
		"channel": channelID, "ts": ts, "text": fallback, "blocks": blocks,
	})
	return err
}

// PostEphemeral shows text to one user only, in the channel.
func (a *API) PostEphemeral(ctx context.Context, channelID, userID, text string) error {
	_, err := a.call(ctx, "chat.postEphemeral", map[string]any{
		"channel": channelID, "user": userID, "text": text,
	})
	return err
}

// AuthTest is a convenience wrapper around API.AuthTest.
// It also returns the bot's granted scopes (nil only when Slack sent no X-OAuth-Scopes header; an empty header gives an empty non-nil slice).
func AuthTest(ctx context.Context, token string, opts ...Option) (userID, teamName string, scopes []string, err error) {
	c := newConfig(opts)
	a := &API{Token: token, BaseURL: c.baseURL, HTTP: c.client}
	userID, teamName, err = a.AuthTest(ctx)
	if err != nil {
		return "", "", nil, err
	}
	scopes, _ = a.Scopes()
	return userID, teamName, scopes, nil
}

// OpenDM is a convenience wrapper around API.OpenDM.
func OpenDM(ctx context.Context, token, userID string, opts ...Option) (string, error) {
	c := newConfig(opts)
	return (&API{Token: token, BaseURL: c.baseURL, HTTP: c.client}).OpenDM(ctx, userID)
}

// Bot sends alerts with a bot token.
type Bot struct {
	api       *API
	channelID string
}

// NewBot returns a Bot posting to channelID (a channel or DM ID).
func NewBot(token, channelID string, opts ...Option) *Bot {
	return &Bot{api: NewAPI(token, opts...), channelID: channelID}
}

// Name implements channel.Notifier.
func (b *Bot) Name() string { return "slack" }

// Send implements channel.Notifier.
func (b *Bot) Send(ctx context.Context, a event.Alert, lvl channel.Level) (channel.MessageRef, error) {
	text, fallback := Render(channel.Fields(a, lvl))
	return b.api.PostMessage(ctx, b.channelID, text, fallback)
}

// Webhook sends alerts through an incoming webhook. Webhooks are send-only:
// they return no message timestamp, so two-way replies will not support
// webhook mode.
type Webhook struct {
	url    string
	client *http.Client
}

// NewWebhook returns a Webhook notifier.
func NewWebhook(url string, opts ...Option) *Webhook {
	c := newConfig(opts)
	return &Webhook{url: url, client: c.client}
}

// Name implements channel.Notifier.
func (w *Webhook) Name() string { return "slack" }

// Send implements channel.Notifier.
func (w *Webhook) Send(ctx context.Context, a event.Alert, lvl channel.Level) (channel.MessageRef, error) {
	text, _ := Render(channel.Fields(a, lvl))
	body, _ := json.Marshal(map[string]any{"text": text, "unfurl_links": false, "unfurl_media": false})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, w.url, bytes.NewReader(body))
	if err != nil {
		return channel.MessageRef{}, fmt.Errorf("slack webhook: %s", cleanErr(err, w.url))
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	resp, err := w.client.Do(req)
	if err != nil {
		return channel.MessageRef{}, channel.TransientIfRequest(ctx, err, fmt.Errorf("slack webhook: request failed: %s", cleanErr(err, w.url)))
	}
	defer func() { _ = resp.Body.Close() }()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	got := strings.TrimSpace(string(data))
	if resp.StatusCode/100 != 2 {
		return channel.MessageRef{}, httpStatusErr(resp, fmt.Errorf("slack webhook: HTTP %d: %s", resp.StatusCode, logx.Redact(got, w.url)))
	}
	if got != "ok" {
		return channel.MessageRef{}, fmt.Errorf("slack webhook: unexpected response: %s", logx.Redact(got, w.url))
	}
	return channel.MessageRef{Channel: "slack"}, nil
}

var escaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")

// esc sanitizes (see channel.Sanitize), applies Slack's escaping of & < > and
// defuses code fences.
func esc(s string) string {
	return defuse(strings.ReplaceAll(escaper.Replace(channel.Sanitize(s)), "```", "ˋˋˋ"))
}

// defuse replaces mrkdwn formatting characters with look-alikes so text from
// Claude or the repository cannot bold, italicise, strike or code-format the
// message. Slack has no escape for them. * ~ and ` are always replaced; _ only
// where Slack could read it as a marker (not inside snake_case words).
func defuse(s string) string {
	if !strings.ContainsAny(s, "*~`_") {
		return s
	}
	rs := []rune(s)
	alnum := func(i int) bool {
		return i >= 0 && i < len(rs) && (unicode.IsLetter(rs[i]) || unicode.IsDigit(rs[i]))
	}
	for i, r := range rs {
		switch r {
		case '*':
			rs[i] = '∗'
		case '~':
			rs[i] = '∼'
		case '`':
			rs[i] = 'ˋ'
		case '_':
			if !alnum(i-1) || !alnum(i+1) {
				rs[i] = '＿'
			}
		}
	}
	return string(rs)
}

// textLimit keeps the section text under Slack's 3000-character cap.
const textLimit = 2900

// Render builds the mrkdwn body and the plain notification fallback text. When
// escaping makes the body exceed textLimit, fields are shortened and the body
// re-rendered so markup is never cut.
func Render(r channel.Rendered) (text, fallback string) {
	for {
		text, fallback = render(r)
		if utf8.RuneCountInString(text) <= textLimit {
			return text, fallback
		}
		var ok bool
		if r, ok = channel.Shrink(r); !ok {
			return text, fallback
		}
	}
}

func render(r channel.Rendered) (text, fallback string) {
	var b strings.Builder
	b.WriteString("*" + esc(r.Title) + "*\n")
	b.WriteString("Project: " + esc(r.Project))
	if r.App != "" {
		b.WriteString("\nApp: " + esc(r.App))
	}
	if r.Branch != "" {
		b.WriteString("\nBranch: " + esc(r.Branch))
	}
	if r.SessionName != "" {
		b.WriteString("\nSession: " + esc(r.SessionName))
	}
	if r.Held != "" {
		b.WriteString("\nHeld: " + esc(r.Held) + " (you were active)")
	}
	if r.Account != "" {
		b.WriteString("\nAccount: " + esc(r.Account))
	}
	if r.Message != "" {
		b.WriteString("\n" + esc(r.Message))
	}
	if r.Tool != "" {
		b.WriteString("\nTool: " + esc(r.Tool))
	}
	if r.Preview != "" {
		p := esc(r.Preview)
		b.WriteString("\n```\n" + p + "\n```")
	}
	fallback = esc(r.Title) + " · " + esc(r.Project)
	if r.SessionName != "" {
		fallback += " · " + esc(r.SessionName)
	}
	return b.String(), fallback
}
