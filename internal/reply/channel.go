package reply

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/robbydf/claude-hookbell/internal/channel/slack"
	"github.com/robbydf/claude-hookbell/internal/channel/telegram"
	"github.com/robbydf/claude-hookbell/internal/logx"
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
	// the buttons.
	Close(ctx context.Context, line string) error
}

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
		cbs, next, err := c.TG.GetCallbacks(ctx, off, t.PollTimeout)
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
		for _, cb := range cbs {
			c.handle(ctx, cb)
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
		if len(cbs) > 0 {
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

// SlackChannel is the Slack side of one request.
type SlackChannel struct {
	Sock *slack.Socket
	Disp *SlackDispatcher
	Log  *logx.Logger

	// Channel and TS address the sent message; Blocks and Fallback reproduce it.
	Channel, TS, Fallback string
	Blocks                json.RawMessage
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
	c.Sock.Run(ctx, func(ctx context.Context, tap slack.Tap) {
		c.Disp.Handle(ctx, tap)
		select {
		case wake <- struct{}{}:
		default:
		}
	})
}
