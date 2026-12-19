// Package telegram implements channel.Notifier for Telegram bots, plus
// helpers used by init/doctor to discover the chat ID.
package telegram

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/robbydf/claude-hookbell/internal/channel"
	"github.com/robbydf/claude-hookbell/internal/event"
	"github.com/robbydf/claude-hookbell/internal/httpx"
	"github.com/robbydf/claude-hookbell/internal/logx"
)

// DefaultBaseURL is the Telegram Bot API host.
const DefaultBaseURL = "https://api.telegram.org"

const maxBody = 4 << 20

type config struct {
	baseURL string
	client  *http.Client
}

// Option configures a Notifier.
type Option func(*config)

// WithBaseURL overrides the API host (for tests).
func WithBaseURL(u string) Option { return func(c *config) { c.baseURL = strings.TrimRight(u, "/") } }

// WithHTTPClient sets the HTTP client.
func WithHTTPClient(h *http.Client) Option { return func(c *config) { c.client = h } }

// Notifier sends alerts to one Telegram chat.
type Notifier struct {
	token, chatID, base string
	client              *http.Client
}

// New returns a Notifier posting to chatID using the bot token.
func New(token, chatID string, opts ...Option) *Notifier {
	c := config{baseURL: DefaultBaseURL}
	for _, o := range opts {
		o(&c)
	}
	if c.client == nil {
		c.client = &http.Client{Timeout: 15 * time.Second, CheckRedirect: httpx.NoRedirect}
	}
	return &Notifier{token: token, chatID: chatID, base: c.baseURL, client: c.client}
}

// BotID is the numeric bot ID, the part of the token before the colon.
func (n *Notifier) BotID() string {
	id, _, _ := strings.Cut(n.token, ":")
	return id
}

// Name implements channel.Notifier.
func (n *Notifier) Name() string { return "telegram" }

type apiResponse struct {
	OK          bool   `json:"ok"`
	Description string `json:"description"`
	Parameters  struct {
		RetryAfter int `json:"retry_after"` // seconds, on 429
	} `json:"parameters"`
	Result json.RawMessage `json:"result"`
}

// APIError is an error response from the Bot API. Its text never contains the
// bot token.
type APIError struct {
	Method      string
	Status      int
	Description string
}

func (e *APIError) Error() string {
	if e.Description != "" {
		return fmt.Sprintf("telegram %s: HTTP %d: %s", e.Method, e.Status, e.Description)
	}
	return fmt.Sprintf("telegram %s: HTTP %d", e.Method, e.Status)
}

// call invokes a Bot API method. Errors never contain the token or URL.
func (n *Notifier) call(ctx context.Context, method string, payload any) (json.RawMessage, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, n.base+"/bot"+n.token+"/"+method, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("telegram %s: %s", method, n.clean(err))
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := n.client.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return nil, channel.TransientIfRequest(ctx, err, fmt.Errorf("telegram %s: request failed: %s", method, n.clean(err)))
	}
	defer func() { _ = resp.Body.Close() }()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	var ar apiResponse
	jerr := json.Unmarshal(data, &ar)
	if jerr == nil && ar.OK && resp.StatusCode/100 == 2 {
		return ar.Result, nil
	}
	e := &APIError{Method: method, Status: resp.StatusCode}
	if jerr == nil && ar.Description != "" {
		e.Description = n.clean(errors.New(ar.Description))
	}
	if channel.TransientStatus(resp.StatusCode) {
		hint := time.Duration(0)
		if jerr == nil && ar.Parameters.RetryAfter > 0 && ar.Parameters.RetryAfter <= 3600 {
			hint = time.Duration(ar.Parameters.RetryAfter) * time.Second
		} else {
			hint = channel.ParseRetryAfter(resp.Header.Get("Retry-After"))
		}
		return nil, channel.Transient(e, hint)
	}
	return nil, e
}

func (n *Notifier) clean(err error) string { return logx.Redact(err.Error(), n.token) }

// Send implements channel.Notifier.
func (n *Notifier) Send(ctx context.Context, a event.Alert, lvl channel.Level) (channel.MessageRef, error) {
	ref, _, err := n.SendWith(ctx, a, lvl, SendOptions{})
	return ref, err
}

// ErrTooLong is returned by SendWith, before anything is sent, when a message
// that must not be truncated does not fit Telegram's size limit.
var ErrTooLong = errors.New("telegram: message too long to send untruncated")

// Review is content a person must read in full to make a decision. It is
// rendered in a <pre> block and never truncated.
type Review struct {
	Warnings    []string // prominent lines above everything else, e.g. "runs outside the sandbox"
	Description string   // Claude's own description of the action, shown labelled; may be empty
	Content     string   // the command, plan or tool input itself
	Notes       []string // plain lines after the content: further settings and grants
}

// descriptionMax caps Claude's own description, which is only a hint.
const descriptionMax = channel.DescriptionMax

func oneLine(s string, max int) string { return channel.OneLine(s, max) }

// SendOptions customises SendWith.
type SendOptions struct {
	Keyboard [][]Button // inline keyboard rows; none when empty
	Footer   string     // plain text appended on its own line

	// Review, when set, replaces the alert's short preview with the full
	// content. Review and Lines are never shortened: SendWith returns
	// ErrTooLong instead.
	Review *Review
	Lines  []string // extra plain lines after the header, e.g. full option labels
	Strict bool     // fail with ErrTooLong rather than shrink the header fields
}

// Build renders the message of an alert exactly as SendWith would send it,
// without any network access. It returns ErrTooLong where SendWith would.
func Build(a event.Alert, lvl channel.Level, o SendOptions) (string, error) {
	r := channel.Fields(a, lvl)
	strict := o.Strict || o.Review != nil || len(o.Lines) > 0
	if o.Review != nil {
		r.Preview = ""
	}
	// The held age is a courtesy: where text must fit as is (strict), it is
	// added only if it still fits, so it can never cost a request its buttons.
	held := r.Held
	var text string
	if strict {
		r.Held = ""
		text = render(r)
	} else {
		text = Render(r)
	}
	if o.Review != nil {
		for _, w := range o.Review.Warnings {
			text += "\n<b>" + esc(oneLine(w, 0)) + "</b>"
		}
		if d := oneLine(o.Review.Description, descriptionMax); d != "" {
			text += "\n" + "Claude's description: " + esc(d)
		}
		text += "\n<pre>" + esc(o.Review.Content) + "</pre>"
		for _, n := range o.Review.Notes {
			text += "\n" + esc(oneLine(n, 0))
		}
	}
	for _, l := range o.Lines {
		text += "\n" + esc(l)
	}
	if o.Footer != "" {
		text += "\n\n" + esc(o.Footer)
	}
	if strict && held != "" {
		if line := "\nHeld: " + esc(held) + " (you were active)"; Len(text+line) <= textLimit {
			text += line
		}
	}
	if strict && Len(text) > textLimit {
		return "", ErrTooLong
	}
	return text, nil
}

// SendWith is Send with an optional inline keyboard and footer line. It also
// returns the exact HTML text that was sent, so the message can be edited later.
func (n *Notifier) SendWith(ctx context.Context, a event.Alert, lvl channel.Level, o SendOptions) (channel.MessageRef, string, error) {
	text, err := Build(a, lvl, o)
	if err != nil {
		return channel.MessageRef{}, "", err
	}
	payload := map[string]any{
		"chat_id":                  n.chatID,
		"text":                     text,
		"parse_mode":               "HTML",
		"disable_web_page_preview": true,
	}
	if len(o.Keyboard) > 0 {
		payload["reply_markup"] = map[string]any{"inline_keyboard": o.Keyboard}
	}
	res, err := n.call(ctx, "sendMessage", payload)
	if err != nil {
		return channel.MessageRef{}, "", err
	}
	var m struct {
		MessageID int64 `json:"message_id"`
		Chat      struct {
			ID int64 `json:"id"`
		} `json:"chat"`
	}
	if err := json.Unmarshal(res, &m); err != nil {
		return channel.MessageRef{}, "", errors.New("telegram sendMessage: invalid result")
	}
	chat := n.chatID
	if m.Chat.ID != 0 {
		chat = strconv.FormatInt(m.Chat.ID, 10)
	}
	ref := channel.MessageRef{Channel: "telegram", ChatID: chat, MessageID: strconv.FormatInt(m.MessageID, 10)}
	return ref, text, nil
}

// GetMe validates the token and returns the bot's username.
func (n *Notifier) GetMe(ctx context.Context) (string, error) {
	res, err := n.call(ctx, "getMe", map[string]any{})
	if err != nil {
		return "", err
	}
	var m struct {
		Username string `json:"username"`
	}
	if err := json.Unmarshal(res, &m); err != nil {
		return "", errors.New("telegram getMe: invalid result")
	}
	return m.Username, nil
}

// WebhookURL returns the webhook URL set on the bot ("" when none). While a
// webhook is set, getUpdates fails with a 409 conflict.
func (n *Notifier) WebhookURL(ctx context.Context) (string, error) {
	res, err := n.call(ctx, "getWebhookInfo", map[string]any{})
	if err != nil {
		return "", err
	}
	var m struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal(res, &m); err != nil {
		return "", errors.New("telegram getWebhookInfo: invalid result")
	}
	return m.URL, nil
}

// Update is a simplified incoming message update.
type Update struct {
	UpdateID  int64
	ChatID    int64
	ChatType  string
	Username  string // sender username
	FirstName string // sender first name
	Text      string
}

func (n *Notifier) getUpdates(ctx context.Context, offset int, timeoutSec int) ([]Update, error) {
	res, err := n.call(ctx, "getUpdates", map[string]any{
		"offset": offset, "timeout": timeoutSec, "allowed_updates": []string{"message"},
	})
	if err != nil {
		return nil, err
	}
	var raw []struct {
		UpdateID int64 `json:"update_id"`
		Message  *struct {
			Text string `json:"text"`
			Chat struct {
				ID   int64  `json:"id"`
				Type string `json:"type"`
			} `json:"chat"`
			From struct {
				Username  string `json:"username"`
				FirstName string `json:"first_name"`
			} `json:"from"`
		} `json:"message"`
	}
	if err := json.Unmarshal(res, &raw); err != nil {
		return nil, errors.New("telegram getUpdates: invalid result")
	}
	var out []Update
	for _, r := range raw {
		if r.Message == nil {
			continue
		}
		out = append(out, Update{UpdateID: r.UpdateID, ChatID: r.Message.Chat.ID, ChatType: r.Message.Chat.Type,
			Username: r.Message.From.Username, FirstName: r.Message.From.FirstName, Text: r.Message.Text})
	}
	return out, nil
}

// GetUpdates fetches message updates with update_id >= offset (no long poll).
func (n *Notifier) GetUpdates(ctx context.Context, offset int) ([]Update, error) {
	return n.getUpdates(ctx, offset, 0)
}

// DiscoverChatID long-polls getUpdates until a message starting with "/start"
// arrives after the call began (returning the latest one; updates already
// queued are discarded) or timeout/ctx expires.
func (n *Notifier) DiscoverChatID(ctx context.Context, timeout time.Duration) (Update, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	offset := 0
	// Acknowledge anything already queued first: a stale /start (possibly from
	// another user) must not be mistaken for the one the user is sending now.
	if old, err := n.getUpdates(ctx, 0, 0); err == nil {
		for _, u := range old {
			if int(u.UpdateID) >= offset {
				offset = int(u.UpdateID) + 1
			}
		}
	}
	for {
		poll := int(time.Until(deadline(ctx)).Seconds())
		if poll > 25 {
			poll = 25
		}
		if poll < 1 {
			poll = 1
		}
		ups, err := n.getUpdates(ctx, offset, poll)
		if err != nil {
			if ctx.Err() != nil {
				return Update{}, errors.New("telegram: timed out waiting for /start message")
			}
			return Update{}, err
		}
		var found *Update
		for i := range ups {
			if ups[i].UpdateID >= int64(offset) {
				offset = int(ups[i].UpdateID) + 1
			}
			if strings.HasPrefix(ups[i].Text, "/start") {
				found = &ups[i]
			}
		}
		if found != nil {
			return *found, nil
		}
		if ctx.Err() != nil {
			return Update{}, errors.New("telegram: timed out waiting for /start message")
		}
	}
}

func deadline(ctx context.Context) time.Time {
	if d, ok := ctx.Deadline(); ok {
		return d
	}
	return time.Now().Add(25 * time.Second)
}

var escaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")

// esc sanitizes (see channel.Sanitize) and HTML-escapes s.
func esc(s string) string { return escaper.Replace(channel.Sanitize(s)) }

// textLimit keeps the body under Telegram's cap of 4096 UTF-16 code units.
const textLimit = 4000

// Len is the length of s in UTF-16 code units, which is how Telegram counts
// the size of a message.
func Len(s string) int {
	n := 0
	for _, r := range s {
		n += utf16.RuneLen(r)
	}
	return n
}

// IsTooLong reports whether err is Telegram refusing a message for its size.
func IsTooLong(err error) bool {
	var ae *APIError
	return errors.As(err, &ae) && ae.Status == http.StatusBadRequest &&
		strings.Contains(strings.ToLower(ae.Description), "too long")
}

// Closing appends the result line to a sent message for the closing edit. When
// both do not fit one message, the old text is dropped except for its first
// line (the headline).
func Closing(text, line string) string {
	out := text + "\n\n" + esc(line)
	if Len(out) <= textLimit {
		return out
	}
	head, _, _ := strings.Cut(text, "\n")
	return head + "\n\n" + esc(line)
}

// Render builds the Telegram HTML message body. When escaping makes it exceed
// textLimit, fields are shortened and it is re-rendered so tags and entities
// are never cut.
func Render(r channel.Rendered) string {
	for {
		out := render(r)
		if Len(out) <= textLimit {
			return out
		}
		var ok bool
		if r, ok = channel.Shrink(r); !ok {
			return out
		}
	}
}

func render(r channel.Rendered) string {
	var b strings.Builder
	b.WriteString("<b>" + esc(r.Title) + "</b>\n")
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
		b.WriteString("\nTool: <code>" + esc(r.Tool) + "</code>")
	}
	if r.Preview != "" {
		b.WriteString("\n<pre>" + esc(r.Preview) + "</pre>")
	}
	return b.String()
}
