package reply

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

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

	toastPicksChanged = "Selection changed on another channel. Check and tap again."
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
	total                   int // number of questions, for the prompt text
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
	if toast == toastPicksChanged {
		// Refused, but the tapped message is redrawn with the current picks.
		nf, res = nf.Clone(), qflow.Result{Refresh: true}
	} else if toast != "" {
		return nil, toast
	}
	fj := &flowJob{step: m.Step, chatID: m.ChatID, messageID: m.MessageID, total: len(r.Flow.Questions)}
	switch {
	case res.Answered:
		fj.text = telegram.Closing(m.Text, answeredLine(capEcho(res.Answer), now))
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
		nf.Posted[idx].Picks = slices.Clone(nf.Picks)
		if toast != toastPicksChanged {
			toast = ""
		}
	case res.Prompt:
		fj.prompt = true
		toast = ""
	}
	r.Flow = &nf
	return fj, toast
}

// applyTap decodes a tapped choice for posted message m and applies it to f.
// toast is non-empty (and f unchanged) when the tap is refused. A refusal with
// toastPicksChanged also asks the caller to redraw the tapped message.
func applyTap(f qflow.Flow, m qflow.PostedMsg, choice, via string) (qflow.Flow, qflow.Result, string) {
	ev, ok := qflow.DecodeChoice(choice)
	if !ok {
		return f, qflow.Result{}, toastExpired
	}
	if ev.Step != m.Step {
		return f, qflow.Result{}, toastInvalid
	}
	ev.Via = via
	ev.Shown, ev.CheckShown = m.Picks, true
	nf, res, err := qflow.Apply(f, ev)
	switch {
	case errors.Is(err, qflow.ErrPicksChanged):
		return f, qflow.Result{}, toastPicksChanged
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
		d.sendForceReply(ectx, id, fj)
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

// MaxTypedRunes is the longest typed answer accepted (after TrimSpace).
const MaxTypedRunes = 2000

// sendForceReply asks for a typed answer to the step of fj and records the
// prompt message, but only if the flow is still typing at that step.
func (d *Dispatcher) sendForceReply(ctx context.Context, id string, fj *flowJob) {
	text := "✍️ Type your answer to question " + strconv.Itoa(fj.step+1) + "/" + strconv.Itoa(fj.total) + " as a reply to this message."
	mid, err := d.TG.SendForceReply(ctx, fj.chatID, text)
	if err != nil {
		d.Log.Error("send prompt", "id", id, "err", err)
		return
	}
	err = d.Store.Update(func(s *state.State) error {
		r, ok := s.Pending[id]
		if !ok || r.Flow == nil || !r.Flow.Typing || r.Flow.TypingVia != state.ChannelTelegram || r.Flow.Step != fj.step {
			return nil
		}
		f := r.Flow.Clone()
		f.Posted = append(f.Posted, qflow.PostedMsg{Step: fj.step, Channel: state.ChannelTelegram, ChatID: fj.chatID, MessageID: mid, Prompt: true})
		r.Flow = &f
		s.Pending[id] = r
		return nil
	})
	if err != nil {
		d.Log.Error("record prompt", "id", id, "err", err)
	}
}

// maxEchoRunes bounds the answer echoed in the closing edit, so the edit fits
// Telegram's limit. The stored answer is never shortened.
const maxEchoRunes = 300

// capEcho is the answer as echoed in the closing edit: sanitized like the
// message body (labels are raw) and bounded. The stored answer stays raw.
func capEcho(s string) string {
	s = channel.Sanitize(s)
	if r := []rune(s); len(r) > maxEchoRunes {
		return string(r[:maxEchoRunes]) + "…"
	}
	return s
}

// refusalReason is the phone-facing reason for a rejected typed answer.
func refusalReason(reason string) string {
	switch reason {
	case channel.ReasonHidden:
		return "contains hidden or unusual characters"
	case channel.ReasonPadded:
		return "contains very long or padded lines"
	}
	return reason
}

// HandleText processes a message that replies to a typing prompt. Messages
// that are not replies to a known prompt, or come from anyone but an allowed
// user in the configured chat, are ignored silently. It reports whether the
// text was accepted as an answer. Typed text is never logged.
func (d *Dispatcher) HandleText(ctx context.Context, m telegram.ReplyMessage) (accepted bool) {
	ctx = context.WithoutCancel(ctx)
	if m.ReplyTo == 0 || m.ChatID != d.ChatID || !slices.Contains(d.Allowed, m.FromID) {
		return false
	}
	chat, prompt := strconv.FormatInt(m.ChatID, 10), strconv.FormatInt(m.ReplyTo, 10)
	var refusal string
	var job *editJob
	var id string
	now := d.now()
	err := d.Store.Update(func(s *state.State) error {
		for rid, r := range s.Pending {
			if r.Flow == nil {
				continue
			}
			pi := slices.IndexFunc(r.Flow.Posted, func(p qflow.PostedMsg) bool {
				return p.Prompt && p.Channel == state.ChannelTelegram && p.ChatID == chat && p.MessageID == prompt
			})
			if pi < 0 {
				continue
			}
			if r.Answer != nil || r.Resolved != "" || !now.Before(r.Expires) ||
				!slices.Contains(r.AllowedUsers, m.FromID) || r.AuthChatID != m.ChatID {
				return nil
			}
			step := r.Flow.Posted[pi].Step
			text := strings.TrimSpace(m.Text)
			if n := utf8.RuneCountInString(text); n > MaxTypedRunes {
				refusal = "too long (at most " + strconv.Itoa(MaxTypedRunes) + " characters)"
			} else if n == 0 {
				refusal = "empty"
			} else if reason, bad := channel.Suspicious(text); bad {
				refusal = refusalReason(reason)
			}
			if refusal != "" {
				// Only a live typing prompt is worth a refusal.
				if r.Flow.Step != step || !r.Flow.Typing || r.Flow.TypingVia != state.ChannelTelegram {
					refusal = ""
				}
				return nil
			}
			nf, res, err := qflow.Apply(*r.Flow, qflow.Event{Kind: qflow.EvText, Step: step, Text: text, Via: state.ChannelTelegram})
			if err != nil || !res.Answered {
				return nil // stale or invalid: ignored silently
			}
			qi := slices.IndexFunc(nf.Posted, func(p qflow.PostedMsg) bool {
				return p.Step == step && p.Channel == state.ChannelTelegram && !p.Prompt
			})
			if qi >= 0 {
				line := telegram.Closing(nf.Posted[qi].Text, answeredLine(capEcho(res.Answer), now))
				nf.Posted[qi].Text, nf.Posted[qi].Closed = line, true
				job = &editJob{nf.Posted[qi].ChatID, nf.Posted[qi].MessageID, line}
			}
			if res.Complete {
				r.Answer = &state.Answer{Choice: ChoiceComplete, By: m.FromID, At: now, Channel: state.ChannelTelegram}
			}
			r.Flow = &nf
			s.Pending[rid] = r
			id = rid
			return nil
		}
		return nil
	})
	if err != nil {
		d.Log.Error("record typed reply", "err", err)
		return false
	}
	if refusal != "" {
		d.Log.Info("typed reply refused", "user", m.FromID, "message", m.MessageID)
		rctx, cancel := context.WithTimeout(ctx, apiTimeout)
		defer cancel()
		if err := d.TG.SendText(rctx, chat, "⚠️ Not accepted: "+refusal+". Reply to the prompt again."); err != nil {
			d.Log.Error("send refusal", "err", err)
		}
		return false
	}
	if id == "" {
		return false
	}
	d.Log.Info("typed reply", "id", id, "user", m.FromID, "message", m.MessageID)
	if job != nil {
		ectx, cancel := context.WithTimeout(ctx, apiTimeout)
		defer cancel()
		if err := d.TG.EditMessage(ectx, job.chatID, job.messageID, job.text); err != nil {
			d.Log.Error("edit message", "id", id, "err", err)
			reopen(d.Store, d.Log, id, state.ChannelTelegram, job.chatID, job.messageID)
		}
	}
	return true
}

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
