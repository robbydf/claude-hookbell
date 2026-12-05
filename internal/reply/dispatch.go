package reply

import (
	"context"
	"slices"
	"strconv"
	"time"

	"github.com/robbydf/claude-hookbell/internal/channel/telegram"
	"github.com/robbydf/claude-hookbell/internal/event"
	"github.com/robbydf/claude-hookbell/internal/logx"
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
	var kind, tool, session, inputHash string
	now := d.now()
	err := d.Store.Update(func(s *state.State) error {
		r, found := s.Pending[id]
		switch {
		case !found:
		case r.Answer != nil:
			toast = toastAnswered
		case r.Resolved != "" || !now.Before(r.Expires):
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
