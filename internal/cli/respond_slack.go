package cli

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"unicode/utf8"

	"github.com/robbydf/claude-hookbell/internal/channel"
	"github.com/robbydf/claude-hookbell/internal/channel/slack"
	"github.com/robbydf/claude-hookbell/internal/config"
	"github.com/robbydf/claude-hookbell/internal/event"
	"github.com/robbydf/claude-hookbell/internal/logx"
	"github.com/robbydf/claude-hookbell/internal/reply"
	"github.com/robbydf/claude-hookbell/internal/secrets"
	"github.com/robbydf/claude-hookbell/internal/state"
)

// slackReply is everything the respond hook needs for Slack replies: the bot
// (to send), the bot-token API (to edit messages), and the Socket Mode client.
type slackReply struct {
	bot   *slack.Bot
	api   *slack.API
	sock  *slack.Socket
	store *state.Store
}

// newSlackReply resolves the bot token and the app-level token. Either missing
// means no Slack replies (the caller sends the plain alert instead).
func newSlackReply(cfg config.Config, store *secrets.Store, st *state.Store, hc, lhc *http.Client, log *logx.Logger) (*slackReply, error) {
	bot, _, err := store.Get(secrets.KeySlackBotToken)
	if err != nil {
		return nil, secretErr(secrets.KeySlackBotToken, err)
	}
	app, _, err := store.Get(secrets.KeySlackAppToken)
	if err != nil {
		return nil, secretErr(secrets.KeySlackAppToken, err)
	}
	return &slackReply{
		bot: slack.NewBot(bot, cfg.Channels.Slack.Channel, slackOptsWith(hc)...),
		api: slack.NewAPI(bot, slackOptsWith(hc)...),
		sock: &slack.Socket{
			API:  slack.NewAPI(app, slackOptsWith(lhc)...),
			HTTP: lhc,
			Log:  log,
		},
		store: st,
	}, nil
}

// channel builds the reply.Channel of a sent request.
func (s *slackReply) channel(log *logx.Logger, m *state.SlackMessage, cfg config.Config) reply.Channel {
	return &reply.SlackChannel{
		Sock: s.sock, Log: log, Channel: m.Channel, TS: m.TS, Fallback: m.Fallback, Blocks: m.Blocks,
		Disp: &reply.SlackDispatcher{Store: s.store, API: s.api, Channel: cfg.Channels.Slack.Channel,
			Allowed: cfg.AllowedSlackUsers(), Log: log},
	}
}

// slackPlan is one way to send a request to Slack.
type slackPlan struct {
	alert       event.Alert
	opts        slack.SendOptions
	interactive bool // whether a phone answer can come back
}

// send posts the request's message, falling back to the deny-only form when
// the review does not fit Slack's limits.
func (s *slackReply) send(ctx context.Context, cfg config.Config, log *logx.Logger, a event.Alert, in event.HookInput, kind event.Kind, id string) replySent {
	lvl, err := channel.ParseLevel(cfg.LevelFor("slack"))
	if err != nil {
		lvl = channel.LevelMinimal
	}
	primary, fallback := slackMessage(a, in, kind, lvl, id)
	sctx, cancel := context.WithTimeout(ctx, cfg.General.HTTPTimeout.D())
	defer cancel()
	ref, blocks, fb, serr := s.bot.SendWith(sctx, primary.alert, lvl, primary.opts)
	plan := primary
	// A review that does not fit, or that Slack refuses, is retried as the
	// deny-only form and then as the plain alert; Allow never comes back.
	if slackRejected(serr) {
		ref, blocks, fb, serr = s.bot.SendWith(sctx, fallback.alert, lvl, fallback.opts)
		plan = fallback
		if slackRejected(serr) {
			log.Error("send failed, retrying as a plain alert", "channel", "slack", "kind", string(kind), "err", serr)
			plain := slackPlan{alert: a, opts: slack.SendOptions{Footer: footerTerminal}}
			ref, blocks, fb, serr = s.bot.SendWith(sctx, plain.alert, lvl, plain.opts)
			plan = plain
		}
	}
	if serr != nil {
		log.Error("send failed", "channel", "slack", "kind", string(kind), "err", serr)
		return replySent{err: serr}
	}
	return replySent{ref: ref, text: fb, blocks: json.RawMessage(blocks), options: len(plan.opts.Buttons),
		interactive: plan.interactive, sent: true}
}

// slackRejected reports whether a send failed because the message does not fit
// Slack's limits or Slack refused its blocks, so a simpler form may succeed.
func slackRejected(err error) bool {
	if errors.Is(err, slack.ErrTooLong) {
		return true
	}
	var ae *slack.APIError
	if !errors.As(err, &ae) {
		return false
	}
	switch ae.Code {
	case "invalid_blocks", "invalid_blocks_format", "msg_too_long", "too_many_blocks":
		return true
	}
	return false
}

// maxSlackButtonLabel is Slack's limit on a button label.
const maxSlackButtonLabel = slack.ButtonLimit

// slackMessage prepares how a request is sent to Slack, with the same policy
// as telegramMessage: Allow and Approve only at content level full and only
// when the whole command, plan or tool input is shown without cutting;
// otherwise the only button is the safe one. Questions get buttons only when
// exactly one single-select question can be shown whole and the buttons
// cannot be confused with each other.
func slackMessage(a event.Alert, in event.HookInput, kind event.Kind, lvl channel.Level, id string) (primary, fallback slackPlan) {
	data := func(choice string) string { return reply.CallbackData(id, choice) }
	switch kind {
	case event.KindPermission, event.KindPlan:
		allow, deny := "✅ Allow", "❌ Deny"
		denyStyle := slack.StyleDanger
		if kind == event.KindPlan {
			allow, deny, denyStyle = "✅ Approve", "✏️ Keep planning", ""
		}
		safe := func(footer string) slackPlan {
			return slackPlan{a, slack.SendOptions{
				Buttons: []slack.Button{{Text: deny, ID: data(reply.ChoiceDeny), Style: denyStyle}}, Footer: footer,
			}, true}
		}
		fallback = safe(footerTooLong)
		if lvl != channel.LevelFull {
			p := safe(footerNeedFull("Slack"))
			return p, p
		}
		rv, ok := reply.Reviewable(in.ToolName, in.ToolInput)
		if !ok {
			return fallback, fallback
		}
		if why := rv.Misleading(); why != "" {
			p := safe(why)
			return p, p
		}
		return slackPlan{a, slack.SendOptions{
			Buttons: []slack.Button{
				{Text: allow, ID: data(reply.ChoiceAllow), Style: slack.StylePrimary},
				{Text: deny, ID: data(reply.ChoiceDeny), Style: denyStyle},
			},
			Review: &slack.Review{Warnings: rv.Warnings, Description: rv.Description, Content: rv.Content, Notes: rv.Notes},
		}, true}, fallback
	}

	terminal := slackPlan{a, slack.SendOptions{Footer: footerTerminal}, false}
	q, ok := reply.SingleQuestion(in.ToolInput)
	if !ok || lvl == channel.LevelMinimal {
		return terminal, terminal
	}
	text := channel.Sanitize(q.Text)
	if utf8.RuneCountInString(text) > channel.MessageLimit {
		return terminal, terminal
	}
	labels := make([]string, len(q.Options))
	btns := make([]string, len(q.Options))
	cut := make([]bool, len(q.Options))
	for i, l := range q.Options {
		labels[i] = channel.Sanitize(l)
		if labels[i] == "" {
			return terminal, terminal
		}
		btns[i] = channel.Truncate(labels[i], maxSlackButtonLabel)
		cut[i] = utf8.RuneCountInString(labels[i]) > maxSlackButtonLabel
	}
	for i := range btns {
		for j := range btns {
			if i != j && (cut[i] || cut[j]) && btns[i] == btns[j] {
				return terminal, terminal // buttons that look the same cannot be told apart
			}
		}
	}
	qa := a
	qa.Message, qa.Preview = text, ""
	var kb []slack.Button
	lines := []string{"Options:"}
	for i := range labels {
		kb = append(kb, slack.Button{Text: btns[i], ID: data("o" + strconv.Itoa(i))})
		lines = append(lines, strconv.Itoa(i+1)+". "+labels[i])
	}
	return slackPlan{qa, slack.SendOptions{Buttons: kb, Lines: lines, Strict: true}, true}, terminal
}
