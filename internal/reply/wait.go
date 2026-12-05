package reply

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/gofrs/flock"

	"github.com/robbydf/claude-hookbell/internal/logx"
	"github.com/robbydf/claude-hookbell/internal/state"
)

// Lock files (in the state directory), each held by the one process that is
// currently receiving taps for that channel: long-polling Telegram, or holding
// the Slack Socket Mode connection.
const (
	PollerLockName = "telegram-poller.lock"
	SlackLockName  = "slack-poller.lock"
)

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
	SocketBackoff   time.Duration // first wait before reconnecting Slack Socket Mode (0 = 1s)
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
// state, and takes part in receiving taps (for every channel whose lock this
// process can take) on behalf of all waiting requests.
type Waiter struct {
	ID      string
	Expires time.Time

	// Channels are the channels the request's message was sent to. Each holds
	// what it needs to edit that message even when the request has vanished
	// from state.
	Channels []Channel

	Store *state.Store
	// LockDir is the directory of the leadership lock files.
	LockDir string
	Log     *logx.Logger
	Timing  Timing
	Now     func() time.Time // time.Now when nil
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
	_ = os.MkdirAll(w.LockDir, 0o700)
	wake := make(chan struct{}, 1)
	leads := make([]*lead, len(w.Channels))
	for i, ch := range w.Channels {
		leads[i] = &lead{ch: ch, lock: state.NewLock(filepath.Join(w.LockDir, ch.LockName()))}
	}
	abortAll := func() {
		for _, l := range leads {
			l.p.abort()
		}
	}
	// stopPoll aborts every receiver at once and waits a bounded time for each
	// goroutine; a lock is released only when its goroutine really ended (the
	// process is about to exit otherwise, which releases it too).
	stopPoll := func() {
		abortAll()
		ps := make([]*poller, len(leads))
		for i, l := range leads {
			ps[i] = &l.p
		}
		for i, ended := range stopAll(ps, stopWait) {
			if ended {
				_ = leads[i].lock.Unlock()
			}
		}
	}
	defer stopPoll()

	timer := time.NewTimer(time.Until(w.Expires))
	defer timer.Stop()
	tick := time.NewTicker(t.Tick)
	defer tick.Stop()

	for {
		for _, l := range leads {
			if l.p.running() {
				continue
			}
			if ok, err := l.lock.TryLock(); err != nil {
				w.Log.Debug("poller lock", "channel", l.ch.Name(), "err", err)
			} else if ok {
				ch := l.ch
				l.p.start(context.WithoutCancel(ctx), func(pctx context.Context) { ch.Lead(pctx, t, wake) })
			}
		}
		if out, done := w.check(); done {
			abortAll()
			w.cleanup(out)
			stopPoll()
			return out
		}
		if w.expired() {
			out := w.finish(state.ResolvedExpired)
			abortAll()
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
		// Abort the receivers before the edits (so nothing else competes for
		// the short time Claude may leave us after a signal) and wait for the
		// goroutines only afterwards.
		abortAll()
		w.cleanup(out)
		stopPoll()
		return out
	}
}

// lead is one channel's receiver and its leadership lock.
type lead struct {
	ch   Channel
	lock *flock.Flock
	p    poller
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
	t := time.NewTimer(max(wait, 0))
	defer t.Stop()
	select {
	case <-p.done:
		p.cancel = nil
		return true
	case <-t.C:
		p.cancel = nil
		return false
	}
}

// stopAll stops every poller against one shared deadline of total and reports
// which ones really ended.
func stopAll(ps []*poller, total time.Duration) []bool {
	deadline := time.Now().Add(total)
	ended := make([]bool, len(ps))
	for i, p := range ps {
		ended[i] = p.stop(time.Until(deadline))
	}
	return ended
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
		if r.Answer != nil && !r.AnswerAllowed() {
			// Only the dispatcher writes answers, and it checks the request's
			// own list. Anything else was written by hand.
			w.Log.Error("ignoring answer from a user the request does not allow", "id", w.ID, "channel", r.Answer.Via())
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
		r.DropText()
		s.Pending[w.ID] = r
		return nil
	})
	if err != nil {
		w.Log.Error("update state", "err", err)
		out = Outcome{Resolved: how}
	}
	return out
}

// cleanup edits the messages for outcomes the waiter owns (a request that
// vanished from state counts as answered elsewhere): every channel's message
// gets the same closing line. After a phone answer the dispatcher already
// edited the message of the channel that was answered; the other channels'
// messages are closed here with the channel the answer came from.
func (w *Waiter) cleanup(out Outcome) {
	lines := make([]string, len(w.Channels))
	switch out.Resolved {
	case state.ResolvedTerminal, "": // "": the request vanished from state
		for i := range lines {
			lines[i] = LineTerminal
		}
	case state.ResolvedExpired:
		for i := range lines {
			lines[i] = LineExpired
		}
	case state.ResolvedPhone:
		if out.Answer == nil {
			return
		}
		via := out.Answer.Via()
		for i, ch := range w.Channels {
			if ch.Name() != via {
				lines[i] = LineAnsweredOn(via)
			}
		}
	default:
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), cleanupTimeout)
	defer cancel()
	var wg sync.WaitGroup
	for i, ch := range w.Channels {
		if lines[i] == "" {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() {
				if r := recover(); r != nil {
					w.Log.Error("panic editing a message", "panic", fmt.Sprint(r))
				}
			}()
			if err := ch.Close(ctx, lines[i]); err != nil {
				w.Log.Error("edit message", "id", w.ID, "channel", ch.Name(), "err", err)
			}
		}()
	}
	wg.Wait()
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
