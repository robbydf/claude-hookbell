package reply

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/robbydf/claude-hookbell/internal/channel/telegram"
	"github.com/robbydf/claude-hookbell/internal/logx"
	"github.com/robbydf/claude-hookbell/internal/state"
)

// PollerLockName is the lock file (in the state directory) held by the one
// process that is currently long-polling Telegram.
const PollerLockName = "telegram-poller.lock"

// cleanupTimeout bounds the closing message edit, and stopWait the wait for
// the poll goroutine. Claude Code may SIGKILL a hook shortly after SIGTERM,
// so the cleanup after a signal must stay short.
const (
	cleanupTimeout = 2 * time.Second
	stopWait       = time.Second
)

// Timing holds the loop intervals; tests shorten them.
type Timing struct {
	Tick            time.Duration // state check / leadership retry interval
	PollTimeout     int           // getUpdates long-poll seconds
	PollGap         time.Duration // pause between polls
	ErrBackoff      time.Duration // after a poll error
	ConflictBackoff time.Duration // after HTTP 409 (another getUpdates consumer)
	MinPollInterval time.Duration // least time between the starts of two getUpdates calls
}

// DefaultTiming is the production timing.
func DefaultTiming() Timing {
	return Timing{Tick: time.Second, PollTimeout: 10, ErrBackoff: 3 * time.Second, ConflictBackoff: 5 * time.Second,
		MinPollInterval: 250 * time.Millisecond}
}

// Outcome is how a wait ended.
type Outcome struct {
	Resolved string        // state.ResolvedPhone, ResolvedTerminal or ResolvedExpired; "" if the request vanished
	Answer   *state.Answer // set when Resolved is phone
}

// Waiter waits for the answer to one pending request that is already stored in
// state, and takes part in polling Telegram on behalf of all waiting requests.
type Waiter struct {
	ID      string
	Text    string // the sent message (HTML), for the closing edit
	Expires time.Time

	// ChatID and MessageID address the sent message, so the closing edit works
	// even when the request has vanished from state.
	ChatID, MessageID string

	Store    *state.Store
	TG       *telegram.Notifier
	Disp     *Dispatcher
	LockPath string
	Log      *logx.Logger
	Timing   Timing
	Now      func() time.Time // time.Now when nil
}

func (w *Waiter) now() time.Time {
	if w.Now != nil {
		return w.Now()
	}
	return time.Now()
}

// expired compares against the wall clock like the dispatcher does. The timer
// below is monotonic and stops while the machine sleeps, so after a suspend or
// clock jump only this check notices that taps are already being refused.
func (w *Waiter) expired() bool {
	return !w.now().Before(w.Expires.Round(0))
}

// Wait blocks until the request is answered on the phone, resolved elsewhere
// (the terminal), expires, or ctx is cancelled (a hook signal, treated as the
// terminal answering). It leaves the message edited and the keyboard removed.
func (w *Waiter) Wait(ctx context.Context) Outcome {
	t := w.Timing
	if t.Tick <= 0 {
		t = DefaultTiming()
	}
	lock := state.NewLock(w.LockPath)
	wake := make(chan struct{}, 1)
	var p poller
	// stopPoll aborts the long-poll at once and waits a bounded time for the
	// goroutine; the lock is released only when it really ended (the process
	// is about to exit otherwise, which releases it too).
	stopPoll := func() {
		if p.stop(stopWait) {
			_ = lock.Unlock()
		}
	}
	defer stopPoll()

	timer := time.NewTimer(time.Until(w.Expires))
	defer timer.Stop()
	tick := time.NewTicker(t.Tick)
	defer tick.Stop()

	for {
		if !p.running() && w.TG != nil {
			if ok, err := lock.TryLock(); err != nil {
				w.Log.Debug("poller lock", "err", err)
			} else if ok {
				p.start(context.WithoutCancel(ctx), func(pctx context.Context) { w.poll(pctx, t, wake) })
			}
		}
		if out, done := w.check(); done {
			p.abort()
			w.cleanup(out)
			stopPoll()
			return out
		}
		if w.expired() {
			out := w.finish(state.ResolvedExpired)
			p.abort()
			w.cleanup(out)
			stopPoll()
			return out
		}
		var out Outcome
		select {
		case <-ctx.Done():
			out = w.finish(state.ResolvedTerminal)
		case <-timer.C:
			out = w.finish(state.ResolvedExpired)
		case <-wake:
			continue
		case <-tick.C:
			continue
		}
		// Abort the poll before the edit (so nothing else competes for the
		// short time Claude may leave us after a signal) and wait for the
		// goroutine only afterwards.
		p.abort()
		w.cleanup(out)
		stopPoll()
		return out
	}
}

// poller runs the long-polling goroutine while this process holds the lock.
type poller struct {
	cancel context.CancelFunc
	done   chan struct{}
}

func (p *poller) running() bool { return p.cancel != nil }

func (p *poller) start(parent context.Context, run func(context.Context)) {
	ctx, cancel := context.WithCancel(parent)
	p.cancel, p.done = cancel, make(chan struct{})
	done := p.done
	go func() {
		defer close(done)
		// Backstop: a panic must never take the hook process down (exit 2
		// would deny the tool). run logs its own panics.
		defer func() { _ = recover() }()
		run(ctx)
	}()
}

// abort cancels the goroutine's context without waiting.
func (p *poller) abort() {
	if p.cancel != nil {
		p.cancel()
	}
}

// stop cancels the goroutine and waits up to wait for it. It reports whether
// the goroutine was running and has ended; a goroutine stuck in a network call
// is left behind (the process exits right after Wait).
func (p *poller) stop(wait time.Duration) bool {
	if p.cancel == nil {
		return false
	}
	p.cancel()
	select {
	case <-p.done:
		p.cancel = nil
		return true
	case <-time.After(wait):
		p.cancel = nil
		return false
	}
}

// check reads the request and reports a final outcome when there is one.
func (w *Waiter) check() (Outcome, bool) {
	snap, err := w.Store.Read()
	if err != nil {
		w.Log.Error("read state", "err", err)
		return Outcome{}, false
	}
	r, ok := snap.Pending[w.ID]
	switch {
	case !ok:
		return Outcome{}, true
	case r.Answer != nil:
		return w.finish(state.ResolvedPhone), true
	case r.Resolved != "":
		return w.finish(r.Resolved), true
	}
	return Outcome{}, false
}

// finish atomically settles the request. A phone answer that was accepted
// before this call always wins; otherwise how is recorded.
func (w *Waiter) finish(how string) Outcome {
	var out Outcome
	err := w.Store.Update(func(s *state.State) error {
		r, ok := s.Pending[w.ID]
		if !ok {
			out = Outcome{}
			return nil
		}
		if r.Answer != nil && !slices.Contains(r.AllowedUsers, r.Answer.By) {
			// Only the dispatcher writes answers, and it checks the request's
			// own list. Anything else was written by hand.
			w.Log.Error("ignoring answer from a user the request does not allow", "id", w.ID, "user", r.Answer.By)
			r.Answer = nil
			if how == state.ResolvedPhone {
				how = state.ResolvedTerminal
			}
		}
		switch {
		case r.Answer != nil:
			r.Resolved = state.ResolvedPhone
			out = Outcome{Resolved: state.ResolvedPhone, Answer: r.Answer}
		case r.Resolved != "":
			out = Outcome{Resolved: r.Resolved}
		default:
			r.Resolved = how
			out = Outcome{Resolved: how}
		}
		r.Text = ""
		s.Pending[w.ID] = r
		return nil
	})
	if err != nil {
		w.Log.Error("update state", "err", err)
		out = Outcome{Resolved: how}
	}
	return out
}

// cleanup edits the message for outcomes the waiter owns (a request that
// vanished from state counts as answered elsewhere). A phone answer was
// already edited by the dispatcher.
func (w *Waiter) cleanup(out Outcome) {
	var line string
	switch out.Resolved {
	case state.ResolvedTerminal, "": // "": the request vanished from state
		line = LineTerminal
	case state.ResolvedExpired:
		line = LineExpired
	default:
		return
	}
	if w.TG == nil || w.Disp == nil {
		return
	}
	chatID, messageID := w.ChatID, w.MessageID
	if chatID == "" || messageID == "" {
		snap, err := w.Store.Read()
		if err != nil {
			return
		}
		r, ok := snap.Pending[w.ID]
		if !ok {
			return
		}
		chatID, messageID = r.ChatID, r.MessageID
	}
	ctx, cancel := context.WithTimeout(context.Background(), cleanupTimeout)
	defer cancel()
	if err := w.TG.EditMessage(ctx, chatID, messageID, telegram.Closing(w.Text, line)); err != nil {
		w.Log.Error("edit message", "id", w.ID, "err", err)
	}
}

// poll long-polls Telegram until ctx is cancelled, dispatching every tap and
// persisting the offset after each batch so another process can take over.
func (w *Waiter) poll(ctx context.Context, t Timing, wake chan<- struct{}) {
	defer func() {
		if r := recover(); r != nil {
			w.Log.Error("panic in telegram poller", "panic", fmt.Sprint(r))
		}
	}()
	bot := w.TG.BotID()
	for ctx.Err() == nil {
		snap, err := w.Store.Read()
		if err != nil {
			w.Log.Error("read state", "err", err)
			sleep(ctx, t.ErrBackoff)
			continue
		}
		off := snap.TelegramOffset
		if snap.TelegramBotID != bot {
			off = 0 // the stored offset belongs to another bot
		}
		started := time.Now()
		cbs, next, err := w.TG.GetCallbacks(ctx, off, t.PollTimeout)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			var ae *telegram.APIError
			if errors.As(err, &ae) && ae.Status == http.StatusConflict {
				w.Log.Error("telegram getUpdates conflict (another consumer or a webhook is set)", "err", err)
				sleep(ctx, t.ConflictBackoff)
				continue
			}
			w.Log.Error("telegram getUpdates", "err", err)
			sleep(ctx, t.ErrBackoff)
			continue
		}
		for _, cb := range cbs {
			w.handle(ctx, cb)
		}
		if next > off || snap.TelegramBotID != bot {
			err := w.Store.Update(func(s *state.State) error {
				if s.TelegramBotID != bot {
					s.TelegramBotID, s.TelegramOffset = bot, next
				} else if next > s.TelegramOffset {
					s.TelegramOffset = next
				}
				return nil
			})
			if err != nil {
				w.Log.Error("persist offset", "err", err)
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
func (w *Waiter) handle(ctx context.Context, cb telegram.Callback) {
	defer func() {
		if r := recover(); r != nil {
			w.Log.Error("panic handling a tap", "panic", fmt.Sprint(r))
		}
	}()
	w.Disp.Handle(ctx, cb)
}

func sleep(ctx context.Context, d time.Duration) {
	if d <= 0 {
		return
	}
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

// LockPathIn returns the poller lock path inside the state directory dir,
// creating the directory.
func LockPathIn(dir string) string {
	_ = os.MkdirAll(dir, 0o700)
	return filepath.Join(dir, PollerLockName)
}
