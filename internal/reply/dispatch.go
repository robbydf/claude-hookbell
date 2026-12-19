package reply

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"time"

	"github.com/robbydf/claude-hookbell/internal/channel"
	"github.com/robbydf/claude-hookbell/internal/channel/telegram"
	"github.com/robbydf/claude-hookbell/internal/event"
	"github.com/robbydf/claude-hookbell/internal/logx"
	"github.com/robbydf/claude-hookbell/internal/reply/qflow"
	"github.com/robbydf/claude-hookbell/internal/state"
)

// apiTimeout bounds each answerCallbackQuery / editMessageText call.
const apiTimeout = 5 * time.Second

// Toasts shown for rejected taps.
const (
	toastExpired  = "Expired"
	toastAnswered = "Already answered"
	toastDenied   = "Not allowed"
	toastRetry    = "Try again"
	toastInvalid  = "Not valid"
)

// Dispatcher validates button taps and records accepted answers in the shared
// state, so the hook process that owns the request (possibly another process
// than the one polling Telegram) can act on them.
type Dispatcher struct {
	Store   *state.Store
	TG      *telegram.Notifier
	ChatID  int64   // the configured chat; taps from other chats are refused
	Allowed []int64 // Telegram user IDs allowed to answer (this process's configuration)
	Log     *logx.Logger
	Now     func() time.Time // time.Now when nil
}

func (d *Dispatcher) now() time.Time {
	if d.Now != nil {
		return d.Now()
	}
	return time.Now()
}

type editJob struct {
	chatID, messageID, text string
}

// Handle processes one tap. It always acknowledges the callback query and
// reports whether an answer was accepted. It is safe to call concurrently
// from several processes; the state lock makes acceptance single-use.
func (d *Dispatcher) Handle(ctx context.Context, cb telegram.Callback) (accepted bool) {
	// Finish even if the caller is being cancelled: a tap that was accepted
	// must also be acknowledged.
	ctx = context.WithoutCancel(ctx)
	id, choice, ok := ParseCallbackData(cb.Data)
	if !ok {
		d.ack(ctx, cb, toastExpired)
		return false
	}
	if !slices.Contains(d.Allowed, cb.FromID) || !cb.HasMessage || cb.ChatID != d.ChatID {
		d.Log.Info("reply refused", "id", id, "reason", "not-allowed", "user", cb.FromID)
		d.ack(ctx, cb, toastDenied)
		return false
	}

	toast := toastExpired
	var job *editJob
	var fj *flowJob
	var kind, tool, session, inputHash string
	now := d.now()
	err := d.Store.Update(func(s *state.State) error {
		r, found := s.Pending[id]
		switch {
		case !found:
		case r.Answer != nil:
			toast = toastAnswered
		case r.Resolved != "" || !now.Before(r.Expires):
		case r.Flow != nil:
			fj, toast = d.flowTap(&r, id, cb, choice, now)
			if fj != nil {
				kind, tool, session, inputHash = r.Kind, r.Tool, r.SessionID, r.InputHash
				s.Pending[id] = r
			}
		case r.MessageID != strconv.FormatInt(cb.MessageID, 10) || r.ChatID != strconv.FormatInt(cb.ChatID, 10):
		case !slices.Contains(r.AllowedUsers, cb.FromID) || r.AuthChatID != cb.ChatID:
			// The request carries the authorization of the process that
			// created it; the polling process's own configuration may differ.
			toast = toastDenied
		case !ValidChoice(r.Kind, choice):
		case !optionInRange(r, choice):
			toast = toastDenied
		default:
			r.Answer = &state.Answer{Choice: choice, By: cb.FromID, At: now, Channel: state.ChannelTelegram}
			job = &editJob{r.ChatID, r.MessageID, telegram.Closing(r.Text, ResultLine(r.Kind, choice, now))}
			r.DropText()
			kind, tool, session, inputHash = r.Kind, r.Tool, r.SessionID, r.InputHash
			toast = Toast(r.Kind, choice)
			s.Pending[id] = r
		}
		return nil
	})
	if err != nil {
		d.Log.Error("record reply", "id", id, "err", err)
		d.ack(ctx, cb, toastRetry)
		return false
	}
	if fj != nil {
		d.Log.Info("reply", "id", id, "kind", kind, "tool", tool, "choice", choice, "user", cb.FromID,
			"session", prefix(session, 8), "input_hash", prefix(inputHash, 12), "message", cb.MessageID)
		d.ack(ctx, cb, toast)
		d.runFlowJob(ctx, id, fj)
		return fj.answered
	}
	if job == nil {
		d.Log.Info("reply refused", "id", id, "reason", toast, "user", cb.FromID)
		d.ack(ctx, cb, toast)
		return false
	}
	d.Log.Info("reply", "id", id, "kind", kind, "tool", tool, "choice", choice, "user", cb.FromID,
		"session", prefix(session, 8), "input_hash", prefix(inputHash, 12), "message", cb.MessageID)
	d.ack(ctx, cb, toast)
	ectx, cancel := context.WithTimeout(ctx, apiTimeout)
	defer cancel()
	if err := d.TG.EditMessage(ectx, job.chatID, job.messageID, job.text); err != nil {
		d.Log.Error("edit message", "id", id, "err", err)
	}
	return true
}

// optionInRange reports whether a question choice indexes one of the buttons
// that were actually offered. Other kinds have no options.
func optionInRange(r state.PendingRequest, choice string) bool {
	if event.Kind(r.Kind) != event.KindQuestion {
		return true
	}
	n, ok := OptionIndex(choice)
	return ok && n < r.Options
}

func (d *Dispatcher) ack(ctx context.Context, cb telegram.Callback, text string) {
	if cb.ID == "" {
		return
	}
	actx, cancel := context.WithTimeout(ctx, apiTimeout)
	defer cancel()
	if err := d.TG.AnswerCallback(actx, cb.ID, text); err != nil {
		d.Log.Error("answer callback", "err", err)
	}
}

// prefix returns at most the first n bytes of s (IDs and hex hashes are ASCII).
func prefix(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// flowJob is what a dispatcher does after a flow event was accepted: edit the
// tapped message (its final body, or a redrawn keyboard), or send the typing
// prompt.
type flowJob struct {
	step                    int
	chatID, messageID, text string
	keyboard                [][]telegram.Button // Telegram: redraw (keep the text)
	blocks                  json.RawMessage     // Slack: the new blocks
	refresh                 bool                // the edit only redraws the buttons
	prompt                  bool
	answered                bool
}

// flowTap applies a tap to a request with a question flow, inside the state
// update. It returns nil and the toast when the tap is refused.
func (d *Dispatcher) flowTap(r *state.PendingRequest, id string, cb telegram.Callback, choice string, now time.Time) (*flowJob, string) {
	idx := postedIndex(r.Flow.Posted, state.ChannelTelegram, strconv.FormatInt(cb.ChatID, 10), strconv.FormatInt(cb.MessageID, 10))
	if idx < 0 {
		return nil, unknownMessageToast(*r.Flow, choice)
	}
	if !slices.Contains(r.AllowedUsers, cb.FromID) || r.AuthChatID != cb.ChatID {
		return nil, toastDenied
	}
	m := r.Flow.Posted[idx]
	nf, res, toast := applyTap(*r.Flow, m, choice, state.ChannelTelegram)
	if toast != "" {
		return nil, toast
	}
	fj := &flowJob{step: m.Step, chatID: m.ChatID, messageID: m.MessageID}
	switch {
	case res.Answered:
		fj.text = telegram.Closing(m.Text, answeredLine(res.Answer, now))
		fj.answered = true
		nf.Posted[idx].Text, nf.Posted[idx].Closed = fj.text, true
		toast = Toast(r.Kind, "")
		if res.Complete {
			r.Answer = &state.Answer{Choice: ChoiceComplete, By: cb.FromID, At: now, Channel: state.ChannelTelegram}
			toast = Toast(r.Kind, ChoiceComplete)
		}
	case res.Refresh:
		// Telegram always offers Other (TelegramChannel.OtherOK), and the
		// buttons do not depend on the content level.
		v := qflow.View(nf, m.Step, false, true, channel.MessageLimit, TelegramMaxLabel)
		fj.text, fj.keyboard, fj.refresh = m.Text, telegramKeyboard(id, v), true
		toast = ""
	case res.Prompt:
		fj.prompt = true
		toast = ""
	}
	r.Flow = &nf
	return fj, toast
}

// applyTap decodes a tapped choice for posted message m and applies it to f.
// toast is non-empty (and f unchanged) when the tap is refused.
func applyTap(f qflow.Flow, m qflow.PostedMsg, choice, via string) (qflow.Flow, qflow.Result, string) {
	ev, ok := qflow.DecodeChoice(choice)
	if !ok {
		return f, qflow.Result{}, toastExpired
	}
	if ev.Step != m.Step {
		return f, qflow.Result{}, toastInvalid
	}
	ev.Via = via
	nf, res, err := qflow.Apply(f, ev)
	switch {
	case errors.Is(err, qflow.ErrStale):
		return f, qflow.Result{}, toastAnswered
	case err != nil:
		return f, qflow.Result{}, toastInvalid
	}
	return nf, res, ""
}

// unknownMessageToast is the toast for a tap on a message the flow does not
// record: "Try again" while the tapped step is still being recorded (the tap
// beat the waiter), "Expired" otherwise.
func unknownMessageToast(f qflow.Flow, choice string) string {
	if ev, ok := qflow.DecodeChoice(choice); ok && ev.Step == f.Step && f.PostedStep < f.Step {
		return toastRetry
	}
	return toastExpired
}

// postedIndex finds the question message (not a prompt) of a flow on a channel.
func postedIndex(posted []qflow.PostedMsg, ch, chatID, messageID string) int {
	for i, m := range posted {
		if m.Channel == ch && !m.Prompt && m.ChatID == chatID && m.MessageID == messageID && m.MessageID != "" {
			return i
		}
	}
	return -1
}

// runFlowJob performs the Telegram edit (or prompt) of an accepted flow event.
func (d *Dispatcher) runFlowJob(ctx context.Context, id string, fj *flowJob) {
	ectx, cancel := context.WithTimeout(ctx, apiTimeout)
	defer cancel()
	switch {
	case fj.prompt:
		d.sendForceReply(ectx, id, fj.step)
	case fj.refresh:
		if err := d.TG.EditMessageKeyboard(ectx, fj.chatID, fj.messageID, fj.text, fj.keyboard); err != nil {
			d.Log.Error("edit message", "id", id, "err", err)
		}
	case fj.answered:
		if err := d.TG.EditMessage(ectx, fj.chatID, fj.messageID, fj.text); err != nil {
			d.Log.Error("edit message", "id", id, "err", err)
			reopen(d.Store, d.Log, id, state.ChannelTelegram, fj.chatID, fj.messageID)
		}
	}
}

// sendForceReply asks for a typed answer to step. Typed answers arrive in a
// later release; until then the Other tap only marks the step as typing.
func (d *Dispatcher) sendForceReply(context.Context, string, int) {}

// reopen clears Closed on a posted message whose final edit failed, so the
// waiter's cleanup still closes it.
func reopen(st *state.Store, log *logx.Logger, id, ch, chatID, messageID string) {
	err := st.Update(func(s *state.State) error {
		r, ok := s.Pending[id]
		if !ok || r.Flow == nil {
			return nil
		}
		if i := postedIndex(r.Flow.Posted, ch, chatID, messageID); i >= 0 {
			f := r.Flow.Clone()
			f.Posted[i].Closed = false
			r.Flow = &f
			s.Pending[id] = r
		}
		return nil
	})
	if err != nil {
		log.Error("update state", "id", id, "err", err)
	}
}
