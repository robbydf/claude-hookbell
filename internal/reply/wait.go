package reply

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/robbydf/claude-hookbell/internal/event"
	"github.com/robbydf/claude-hookbell/internal/logx"
	"github.com/robbydf/claude-hookbell/internal/reply/qflow"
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
	// Flow is a deep copy of the request's question flow taken when it was
	// settled, before its message bodies were dropped: the only source for
	// the flow's cleanup and decision. nil without a flow.
	Flow *qflow.Flow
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

	// FlowMode marks a request with a question flow: the waiter posts each
	// next question (Alert gives the message context) and closes the flow's
	// messages instead of calling Channel.Close.
	FlowMode bool
	Alert    event.Alert

	adv advanceState
	// bodies holds the last message bodies of the flow this waiter saw in
	// state. Another process that resolves the request (tool-done, a new
	// prompt) drops the bodies from state before this waiter settles it; the
	// closing edits then fall back to these.
	bodies map[string]qflow.PostedMsg
}

func bodyKey(m qflow.PostedMsg) string { return m.Channel + "\x00" + m.ChatID + "\x00" + m.MessageID }

// remember records the message bodies of f.
func (w *Waiter) remember(f *qflow.Flow) {
	if f == nil {
		return
	}
	if w.bodies == nil {
		w.bodies = map[string]qflow.PostedMsg{}
	}
	for _, m := range f.Posted {
		if m.Text != "" || len(m.Blocks) > 0 {
			w.bodies[bodyKey(m)] = m
		}
	}
}

// withBody returns m with its body restored from what this waiter saw when
// state no longer has it.
func (w *Waiter) withBody(m qflow.PostedMsg) qflow.PostedMsg {
	if m.Text == "" && len(m.Blocks) == 0 {
		if b, ok := w.bodies[bodyKey(m)]; ok {
			m.Text, m.Blocks = b.Text, b.Blocks
		}
	}
	return m
}

// postAttempts is how often a channel may fail to post one step before it is
// left out for the rest of the call.
const postAttempts = 3

// postTimeout bounds one Post or Edit made while advancing.
const postTimeout = 10 * time.Second

// advanceState is the waiter's own bookkeeping of posting the next steps.
type advanceState struct {
	step    int            // the step fails counts
	fails   map[string]int // per channel, for step
	skipped map[string]bool
	stalled bool // no channel could post a step: stop advancing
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
		if w.FlowMode && ctx.Err() == nil {
			w.advance(ctx)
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
	lock state.Lock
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
	if ok {
		w.remember(r.Flow)
	}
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
		out = Outcome{}
		if !ok {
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
		if r.Flow != nil {
			f := r.Flow.Clone()
			out.Flow = &f
		}
		switch {
		case r.Answer != nil:
			r.Resolved = state.ResolvedPhone
			out.Resolved, out.Answer = state.ResolvedPhone, r.Answer
		case r.Resolved != "":
			out.Resolved = r.Resolved
		default:
			r.Resolved = how
			out.Resolved = how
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
	if w.FlowMode {
		w.cleanupFlow(out)
		return
	}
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

// channel returns the waiter's channel called name.
func (w *Waiter) channel(name string) Channel {
	for _, ch := range w.Channels {
		if ch.Name() == name {
			return ch
		}
	}
	return nil
}

// cleanupFlow closes the flow's open messages: after the terminal, a timeout
// or the request vanishing, every message not already closed gets the same
// line; after a phone completion only the last step's other copies are closed
// ("Answered on X"). Typing prompts are left as they are.
func (w *Waiter) cleanupFlow(out Outcome) {
	if out.Flow == nil {
		return // the request left the state file
	}
	f := out.Flow
	var edits []qflow.PostedMsg
	var lines []string
	add := func(m qflow.PostedMsg, line string) {
		if m.Prompt || m.Closed {
			return
		}
		edits, lines = append(edits, w.withBody(m)), append(lines, line)
	}
	switch out.Resolved {
	case state.ResolvedTerminal:
		for _, m := range f.Posted {
			add(m, LineTerminal)
		}
	case state.ResolvedExpired:
		for _, m := range f.Posted {
			add(m, LineExpired)
		}
	case state.ResolvedPhone:
		if out.Answer == nil || out.Answer.Choice != ChoiceComplete || !f.Complete() || len(f.AnsweredVia) < len(f.Questions) {
			// Not a completed flow: no decision is printed, the terminal answers.
			for _, m := range f.Posted {
				add(m, LineTerminal)
			}
			break
		}
		// Every answered step's copies on the other channels, including any
		// whose "Answered on X" edit failed while advancing.
		for _, m := range f.Posted {
			if m.Step >= 0 && m.Step < len(f.AnsweredVia) && m.Channel != f.AnsweredVia[m.Step] {
				add(m, LineAnsweredOn(f.AnsweredVia[m.Step]))
			}
		}
	default:
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), cleanupTimeout)
	defer cancel()
	w.editAll(ctx, edits, lines)
}

// editAll edits messages concurrently, each with its line, and reports which
// edits succeeded.
func (w *Waiter) editAll(ctx context.Context, msgs []qflow.PostedMsg, lines []string) []bool {
	ok := make([]bool, len(msgs))
	var wg sync.WaitGroup
	for i, m := range msgs {
		ch := w.channel(m.Channel)
		if ch == nil {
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
			if err := ch.Edit(ctx, m, lines[i]); err != nil {
				w.Log.Error("edit message", "id", w.ID, "channel", ch.Name(), "err", err)
				return
			}
			ok[i] = true
		}()
	}
	wg.Wait()
	return ok
}

// advance moves the flow's messages on once a step was answered: it closes the
// answered step's copies on the other channels ("Answered on X") and posts the
// next question on every channel. Only the waiter posts; every change to the
// flow is made inside a state update. It is called each tick and on wake.
func (w *Waiter) advance(ctx context.Context) {
	if w.adv.stalled {
		return
	}
	snap, err := w.Store.Read()
	if err != nil {
		return
	}
	r, ok := snap.Pending[w.ID]
	if !ok || r.Flow == nil || r.Answer != nil || r.Resolved != "" {
		return
	}
	f := r.Flow
	if f.Complete() || f.Step <= f.PostedStep || f.Step >= len(f.Questions) {
		return
	}
	// 1. Close the other channels' copies of the answered steps.
	var closing []qflow.PostedMsg
	var lines []string
	for _, m := range f.Posted {
		if m.Prompt || m.Closed || m.Step >= f.Step || m.Step >= len(f.AnsweredVia) || m.Channel == f.AnsweredVia[m.Step] {
			continue
		}
		closing, lines = append(closing, m), append(lines, LineAnsweredOn(f.AnsweredVia[m.Step]))
	}
	if len(closing) > 0 {
		ectx, cancel := context.WithTimeout(ctx, postTimeout)
		done := w.editAll(ectx, closing, lines)
		cancel()
		var closed []qflow.PostedMsg
		for i, m := range closing {
			if done[i] {
				closed = append(closed, m)
			}
		}
		w.markClosed(closed)
	}

	// 2. Post the next step wherever it is missing.
	step := f.Step
	if w.adv.step != step || w.adv.fails == nil {
		w.adv.step, w.adv.fails = step, map[string]int{}
	}
	if w.adv.skipped == nil {
		w.adv.skipped = map[string]bool{}
	}
	have := map[string]bool{}
	for _, m := range f.Posted {
		if m.Step == step && !m.Prompt {
			have[m.Channel] = true
		}
	}
	for _, ch := range w.Channels {
		name := ch.Name()
		if have[name] || w.adv.skipped[name] {
			continue
		}
		pctx, cancel := context.WithTimeout(ctx, postTimeout)
		m, err := w.post(pctx, ch, *f, step)
		cancel()
		if err != nil {
			w.Log.Error("post next question", "id", w.ID, "channel", name, "step", step, "err", err)
			if w.adv.fails[name]++; w.adv.fails[name] >= postAttempts {
				w.adv.skipped[name] = true
			}
			continue
		}
		m.Step, m.Channel = step, name
		m.Picks = slices.Clone(f.Picks) // what the rendered View showed
		if w.record(ctx, m) {
			have[name] = true
		}
	}

	// 3. Every channel that can has the step: it is posted.
	all := len(have) > 0
	for _, ch := range w.Channels {
		if !have[ch.Name()] && !w.adv.skipped[ch.Name()] {
			all = false
		}
	}
	if all {
		err := w.Store.Update(func(s *state.State) error {
			r, ok := s.Pending[w.ID]
			if !ok || r.Flow == nil || r.Flow.Step != step || r.Flow.PostedStep >= step {
				return nil
			}
			nf := r.Flow.Clone()
			nf.PostedStep = step
			r.Flow = &nf
			s.Pending[w.ID] = r
			return nil
		})
		if err != nil {
			w.Log.Error("update state", "id", w.ID, "err", err)
		}
		return
	}

	// 4. No channel could post it: say so on the last posted step's messages
	// and leave the rest to the terminal.
	if len(have) == 0 && len(w.adv.skipped) >= len(w.Channels) {
		w.adv.stalled = true
		snap, err := w.Store.Read()
		if err != nil {
			return
		}
		r, ok := snap.Pending[w.ID]
		if !ok || r.Flow == nil {
			return
		}
		// The open messages, plus the answered copy of the last posted step
		// (its stored body is the "✅" one); copies closed "Answered on X"
		// stay as they are.
		f := r.Flow
		answeredOn := func(m qflow.PostedMsg) bool {
			return m.Step == f.PostedStep && m.Step < len(f.AnsweredVia) && m.Channel == f.AnsweredVia[m.Step]
		}
		var msgs []qflow.PostedMsg
		var lines []string
		for _, m := range f.Posted {
			if !m.Prompt && (!m.Closed || answeredOn(m)) {
				msgs, lines = append(msgs, w.withBody(m)), append(lines, LineNoNext)
			}
		}
		ectx, cancel := context.WithTimeout(ctx, postTimeout)
		w.editAll(ectx, msgs, lines)
		cancel()
		w.markClosed(msgs)
	}
}

// post calls ch.Post, turning a panic into an error.
func (w *Waiter) post(ctx context.Context, ch Channel, f qflow.Flow, step int) (m qflow.PostedMsg, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic: %v", r)
		}
	}()
	return ch.Post(ctx, w.Alert, f, step)
}

// record appends a posted message to the flow unless one for its step and
// channel is already there. It reports whether the flow has one now. A message
// whose request was answered, resolved or moved on to another step while it
// was being posted is not recorded; it is closed instead.
func (w *Waiter) record(ctx context.Context, m qflow.PostedMsg) bool {
	var has bool
	var line string
	err := w.Store.Update(func(s *state.State) error {
		line = ""
		r, ok := s.Pending[w.ID]
		if !ok || r.Flow == nil {
			return nil
		}
		for _, p := range r.Flow.Posted {
			if p.Step == m.Step && p.Channel == m.Channel && !p.Prompt {
				has = true
				return nil
			}
		}
		if r.Resolved != "" || r.Answer != nil || r.Flow.Step != m.Step {
			line = staleLine(r, m)
			return nil
		}
		w.remember(&qflow.Flow{Posted: []qflow.PostedMsg{m}})
		nf := r.Flow.Clone()
		nf.Posted = append(nf.Posted, m)
		r.Flow = &nf
		s.Pending[w.ID] = r
		has = true
		return nil
	})
	if err != nil {
		w.Log.Error("update state", "id", w.ID, "err", err)
		return false
	}
	if line != "" {
		if ch := w.channel(m.Channel); ch != nil {
			cctx, cancel := context.WithTimeout(ctx, postTimeout)
			defer cancel()
			if err := ch.Edit(cctx, m, line); err != nil {
				w.Log.Error("edit message", "id", w.ID, "channel", m.Channel, "err", err)
			}
		}
	}
	return has
}

// staleLine is the closing line for a message posted for m.Step that must not
// be recorded: the same lines cleanup uses for each situation.
func staleLine(r state.PendingRequest, m qflow.PostedMsg) string {
	switch {
	case r.Resolved == state.ResolvedExpired:
		return LineExpired
	case r.Resolved != "" && r.Resolved != state.ResolvedPhone:
		return LineTerminal
	}
	f := r.Flow
	if m.Step < len(f.AnsweredVia) && f.AnsweredVia[m.Step] != m.Channel {
		return LineAnsweredOn(f.AnsweredVia[m.Step])
	}
	return LineTerminal
}

// markClosed sets Closed on the flow's copies of msgs.
func (w *Waiter) markClosed(msgs []qflow.PostedMsg) {
	if len(msgs) == 0 {
		return
	}
	err := w.Store.Update(func(s *state.State) error {
		r, ok := s.Pending[w.ID]
		if !ok || r.Flow == nil {
			return nil
		}
		nf := r.Flow.Clone()
		for _, m := range msgs {
			if i := postedIndex(nf.Posted, m.Channel, m.ChatID, m.MessageID); i >= 0 {
				nf.Posted[i].Closed = true
			}
		}
		r.Flow = &nf
		s.Pending[w.ID] = r
		return nil
	})
	if err != nil {
		w.Log.Error("update state", "id", w.ID, "err", err)
	}
}
