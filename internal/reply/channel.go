package reply

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/robbydf/claude-hookbell/internal/channel"
	"github.com/robbydf/claude-hookbell/internal/channel/slack"
	"github.com/robbydf/claude-hookbell/internal/channel/telegram"
	"github.com/robbydf/claude-hookbell/internal/event"
	"github.com/robbydf/claude-hookbell/internal/logx"
	"github.com/robbydf/claude-hookbell/internal/reply/qflow"
	"github.com/robbydf/claude-hookbell/internal/state"
)

// Channel is one phone channel a pending request's message was sent to. The
// waiter races for each channel's leadership lock and runs Lead while it holds
// it; Close edits the request's own message there.
type Channel interface {
	Name() string     // state.ChannelTelegram or state.ChannelSlack
	LockName() string // leadership lock file name in the state directory
	// Lead receives and dispatches taps for every waiting request until ctx is
	// cancelled, sending on wake after it has handled some.
	Lead(ctx context.Context, t Timing, wake chan<- struct{})
	// Close replaces the request's message by its text plus line and removes
	// the buttons. Only for permission and plan requests (no question flow).
	Close(ctx context.Context, line string) error

	// Post sends step of a question flow, rendered at the channel's own
	// content level (never minimal), and returns what it posted.
	Post(ctx context.Context, a event.Alert, f qflow.Flow, step int) (qflow.PostedMsg, error)
	// Fits reports, without any network access, whether Post of step would
	// pass the channel's size limits. It renders exactly as Post does.
	Fits(a event.Alert, f qflow.Flow, step int) bool
	// Edit replaces a posted flow message by its stored body plus line
	// (escaped by the channel) and removes the buttons.
	Edit(ctx context.Context, m qflow.PostedMsg, line string) error
	// OtherOK reports whether the channel can take a typed "Other" answer.
	OtherOK() bool
}

// Button caption limits for question steps: Telegram keeps the old 40 runes;
// Slack leaves room for the "☑ " toggle mark within its 75.
const (
	TelegramMaxLabel = 40
	SlackMaxLabel    = slack.ButtonLimit - 2
)

// stepMessage turns a rendered step into the alert and extra lines a channel
// sends: a single question is the message itself; with several, the message
// is "Question i/n" and the question follows. Lines are plain text.
func stepMessage(a event.Alert, v qflow.StepView) (event.Alert, []string) {
	qa := a
	qa.Preview = ""
	if len(v.Lines) == 0 {
		return qa, nil
	}
	lines := []string{""}
	if v.Header == "" {
		qa.Message = v.Lines[0]
	} else {
		qa.Message = v.Header
		lines = append(lines, v.Lines[0], "")
	}
	return qa, append(lines, v.Lines[1:]...)
}

// telegramKeyboard is the inline keyboard of a rendered step.
func telegramKeyboard(id string, v qflow.StepView) [][]telegram.Button {
	var kb [][]telegram.Button
	for _, row := range v.Rows {
		var r []telegram.Button
		for _, b := range row {
			r = append(r, telegram.Button{Text: b.Text, Data: CallbackData(id, b.Choice)})
		}
		kb = append(kb, r)
	}
	return kb
}

// slackButtons are the buttons of a rendered step (one actions block).
func slackButtons(id string, v qflow.StepView) []slack.Button {
	var out []slack.Button
	for _, row := range v.Rows {
		for _, b := range row {
			out = append(out, slack.Button{Text: b.Text, ID: CallbackData(id, b.Choice)})
		}
	}
	return out
}

// answeredLine is the line appended to the message whose step was answered.
func answeredLine(answer string, at time.Time) string {
	return "✅ " + answer + " (from phone " + at.Format("15:04") + ")"
}

// LineNoNext is appended to the open messages when no channel could post the
// next question.
const LineNoNext = "⚠️ Could not send the next question — answer in the app/terminal"

// Label is the display name of a channel.
func Label(name string) string {
	switch name {
	case state.ChannelSlack:
		return "Slack"
	case state.ChannelTelegram:
		return "Telegram"
	}
	return name
}

// LineAnsweredOn is the line appended to the message of a channel that was not
// the one the answer came from.
func LineAnsweredOn(name string) string { return "↩️ Answered on " + Label(name) }

// TelegramChannel is the Telegram side of one request.
type TelegramChannel struct {
	Store *state.Store
	TG    *telegram.Notifier
	Disp  *Dispatcher
	Log   *logx.Logger

	// ChatID, MessageID and Text (HTML) address and reproduce the sent message.
	ChatID, MessageID, Text string

	// ReqID and Level are what Post needs for a question flow: the request
	// ID for the callback data, and the content level to render at.
	ReqID string
	Level channel.Level
}

// OtherOK implements Channel: Telegram takes typed answers as a reply.
func (c *TelegramChannel) OtherOK() bool { return true }

// sendOptions is the message of step: what Post sends and Fits checks.
func (c *TelegramChannel) sendOptions(a event.Alert, f qflow.Flow, step int) (event.Alert, telegram.SendOptions) {
	v := qflow.View(f, step, c.Level == channel.LevelFull, c.OtherOK(), channel.MessageLimit, TelegramMaxLabel)
	qa, lines := stepMessage(a, v)
	return qa, telegram.SendOptions{Keyboard: telegramKeyboard(c.ReqID, v), Lines: lines, Strict: true}
}

// Fits implements Channel.
func (c *TelegramChannel) Fits(a event.Alert, f qflow.Flow, step int) bool {
	qa, o := c.sendOptions(a, f, step)
	_, err := telegram.Build(qa, c.Level, o)
	return err == nil
}

// Post implements Channel.
func (c *TelegramChannel) Post(ctx context.Context, a event.Alert, f qflow.Flow, step int) (qflow.PostedMsg, error) {
	qa, o := c.sendOptions(a, f, step)
	ref, text, err := c.TG.SendWith(ctx, qa, c.Level, o)
	if err != nil {
		return qflow.PostedMsg{}, err
	}
	return qflow.PostedMsg{Step: step, Channel: state.ChannelTelegram, ChatID: ref.ChatID, MessageID: ref.MessageID, Text: text}, nil
}

// Edit implements Channel.
func (c *TelegramChannel) Edit(ctx context.Context, m qflow.PostedMsg, line string) error {
	return c.TG.EditMessage(ctx, m.ChatID, m.MessageID, telegram.Closing(m.Text, line))
}

// Name implements Channel.
func (c *TelegramChannel) Name() string { return state.ChannelTelegram }

// LockName implements Channel.
func (c *TelegramChannel) LockName() string { return PollerLockName }

// Close implements Channel.
func (c *TelegramChannel) Close(ctx context.Context, line string) error {
	return c.TG.EditMessage(ctx, c.ChatID, c.MessageID, telegram.Closing(c.Text, line))
}

// Lead long-polls Telegram until ctx is cancelled, dispatching every tap and
// persisting the offset after each batch so another process can take over.
func (c *TelegramChannel) Lead(ctx context.Context, t Timing, wake chan<- struct{}) {
	defer func() {
		if r := recover(); r != nil {
			c.Log.Error("panic in telegram poller", "panic", fmt.Sprint(r))
		}
	}()
	bot := c.TG.BotID()
	for ctx.Err() == nil {
		snap, err := c.Store.Read()
		if err != nil {
			c.Log.Error("read state", "err", err)
			sleep(ctx, t.ErrBackoff)
			continue
		}
		off := snap.TelegramOffset
		if snap.TelegramBotID != bot {
			off = 0 // the stored offset belongs to another bot
		}
		started := time.Now()
		cbs, msgs, next, err := c.TG.GetReplies(ctx, off, t.PollTimeout)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			var ae *telegram.APIError
			if errors.As(err, &ae) && ae.Status == http.StatusConflict {
				c.Log.Error("telegram getUpdates conflict (another consumer or a webhook is set)", "err", err)
				sleep(ctx, t.ConflictBackoff)
				continue
			}
			c.Log.Error("telegram getUpdates", "err", err)
			sleep(ctx, t.ErrBackoff)
			continue
		}
		// Dispatch in update_id order: a reply followed by a tap in one batch
		// must be handled in that order.
		for len(cbs) > 0 || len(msgs) > 0 {
			if len(msgs) == 0 || (len(cbs) > 0 && cbs[0].UpdateID < msgs[0].UpdateID) {
				c.handle(ctx, cbs[0])
				cbs = cbs[1:]
			} else {
				c.handleText(ctx, msgs[0])
				msgs = msgs[1:]
			}
		}
		if next > off || snap.TelegramBotID != bot {
			err := c.Store.Update(func(s *state.State) error {
				if s.TelegramBotID != bot {
					s.TelegramBotID, s.TelegramOffset = bot, next
				} else if next > s.TelegramOffset {
					s.TelegramOffset = next
				}
				return nil
			})
			if err != nil {
				c.Log.Error("persist offset", "err", err)
			}
		}
		if next > off {
			select {
			case wake <- struct{}{}:
			default:
			}
		}
		sleep(ctx, t.PollGap)
		// A getUpdates that returns at once (a proxy, a misbehaving server)
		// must not turn the loop into a busy one.
		sleep(ctx, t.MinPollInterval-time.Since(started))
	}
}

// handle dispatches one tap; a panic costs that tap only.
func (c *TelegramChannel) handle(ctx context.Context, cb telegram.Callback) {
	defer func() {
		if r := recover(); r != nil {
			c.Log.Error("panic handling a tap", "panic", fmt.Sprint(r))
		}
	}()
	c.Disp.Handle(ctx, cb)
}

// handleText dispatches one message; a panic costs that message only.
func (c *TelegramChannel) handleText(ctx context.Context, m telegram.ReplyMessage) {
	defer func() {
		if r := recover(); r != nil {
			c.Log.Error("panic handling a message", "panic", fmt.Sprint(r))
		}
	}()
	c.Disp.HandleText(ctx, m)
}

// SlackChannel is the Slack side of one request.
type SlackChannel struct {
	Sock *slack.Socket
	Disp *SlackDispatcher
	Log  *logx.Logger

	// Channel and TS address the sent message; Blocks and Fallback reproduce it.
	Channel, TS, Fallback string
	Blocks                json.RawMessage

	// Bot, ReqID and Level are what Post needs for a question flow.
	Bot   *slack.Bot
	ReqID string
	Level channel.Level
}

// OtherOK implements Channel: typed answers are thread replies, which the bot
// can read only with the history scope of the configured channel. Unknown
// scopes (no Web API response seen yet) count as missing.
func (c *SlackChannel) OtherOK() bool {
	if c.Disp == nil || c.Disp.API == nil {
		return false
	}
	scopes, known := c.Disp.API.Scopes()
	return known && slack.HasHistoryScope(scopes, c.Disp.Channel)
}

// sendOptions is the message of step: what Post sends and Fits checks.
func (c *SlackChannel) sendOptions(a event.Alert, f qflow.Flow, step int) (event.Alert, slack.SendOptions) {
	v := qflow.View(f, step, c.Level == channel.LevelFull, c.OtherOK(), channel.MessageLimit, SlackMaxLabel)
	qa, lines := stepMessage(a, v)
	return qa, slack.SendOptions{Buttons: slackButtons(c.ReqID, v), Lines: lines, Strict: true}
}

// Fits implements Channel. slack.Blocks is what SendWith builds from.
func (c *SlackChannel) Fits(a event.Alert, f qflow.Flow, step int) bool {
	qa, o := c.sendOptions(a, f, step)
	_, _, err := slack.Blocks(qa, c.Level, o)
	return err == nil
}

// Post implements Channel.
func (c *SlackChannel) Post(ctx context.Context, a event.Alert, f qflow.Flow, step int) (qflow.PostedMsg, error) {
	qa, o := c.sendOptions(a, f, step)
	ref, blocks, fb, err := c.Bot.SendWith(ctx, qa, c.Level, o)
	if err != nil {
		return qflow.PostedMsg{}, err
	}
	return qflow.PostedMsg{Step: step, Channel: state.ChannelSlack, ChatID: ref.ChatID, MessageID: ref.MessageID,
		Text: fb, Blocks: blocks}, nil
}

// Edit implements Channel.
func (c *SlackChannel) Edit(ctx context.Context, m qflow.PostedMsg, line string) error {
	blocks, fb := slack.Closing(m.Blocks, m.Text, line)
	return c.Disp.API.UpdateMessage(ctx, m.ChatID, m.MessageID, blocks, fb)
}

// Name implements Channel.
func (c *SlackChannel) Name() string { return state.ChannelSlack }

// LockName implements Channel.
func (c *SlackChannel) LockName() string { return SlackLockName }

// Close implements Channel.
func (c *SlackChannel) Close(ctx context.Context, line string) error {
	blocks, fb := slack.Closing(c.Blocks, c.Fallback, line)
	return c.Disp.API.UpdateMessage(ctx, c.Channel, c.TS, blocks, fb)
}

// Lead holds the Socket Mode connection until ctx is cancelled, dispatching
// every tap. It returns once the taps in flight are done.
func (c *SlackChannel) Lead(ctx context.Context, t Timing, wake chan<- struct{}) {
	defer func() {
		if r := recover(); r != nil {
			c.Log.Error("panic in slack socket", "panic", fmt.Sprint(r))
		}
	}()
	if t.SocketBackoff > 0 {
		c.Sock.MinBackoff = t.SocketBackoff
	}
	c.Sock.OnReply = func(ctx context.Context, r slack.ThreadReply) {
		defer func() {
			if p := recover(); p != nil {
				c.Log.Error("panic handling a thread reply", "panic", fmt.Sprint(p))
			}
		}()
		if c.Disp.HandleThread(ctx, r) {
			select {
			case wake <- struct{}{}:
			default:
			}
		}
	}
	c.Sock.Run(ctx, func(ctx context.Context, tap slack.Tap) {
		c.Disp.Handle(ctx, tap)
		select {
		case wake <- struct{}{}:
		default:
		}
	})
}
