package reply

import (
	"context"
	"encoding/json"
	"slices"
	"sync"
	"time"

	"github.com/robbydf/claude-hookbell/internal/channel"
	"github.com/robbydf/claude-hookbell/internal/channel/slack"
	"github.com/robbydf/claude-hookbell/internal/logx"
	"github.com/robbydf/claude-hookbell/internal/reply/qflow"
	"github.com/robbydf/claude-hookbell/internal/state"
)

// Short notices shown (to the tapper only) when a tap is refused. They never
// carry any content of the request.
const (
	noticeExpired  = "This request has expired."
	noticeAnswered = "Already answered."
	noticeDenied   = "You are not allowed to answer this."
	noticeRetry    = "Something went wrong, please try again."
	noticeInvalid  = "Not valid."
)

// slackNotice maps a refusal toast of the shared flow code to its Slack notice.
var slackNotice = map[string]string{
	toastExpired: noticeExpired, toastAnswered: noticeAnswered, toastDenied: noticeDenied, toastInvalid: noticeInvalid,
	toastRetry: noticeRetry,
}

// SlackDispatcher validates Slack button taps like Dispatcher does for
// Telegram and records accepted answers in the shared state.
type SlackDispatcher struct {
	Store   *state.Store
	API     *slack.API // bot token: chat.update and chat.postEphemeral
	Channel string     // the configured channel; taps from other channels are refused
	Allowed []string   // Slack user IDs allowed to answer (this process's configuration)
	Log     *logx.Logger
	Now     func() time.Time // time.Now when nil

	mu      sync.Mutex
	noticed map[string]time.Time // last refusal notice per user
}

// noticeEvery is the least time between two refusal notices to one user.
const noticeEvery = 10 * time.Second

// allowNotice reports whether a notice to the user may go out now, and records it.
func (d *SlackDispatcher) allowNotice(user string) bool {
	now := d.now()
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.noticed == nil {
		d.noticed = map[string]time.Time{}
	}
	if last, ok := d.noticed[user]; ok && now.Sub(last) < noticeEvery {
		return false
	}
	if len(d.noticed) > 256 {
		for u, at := range d.noticed {
			if now.Sub(at) >= noticeEvery {
				delete(d.noticed, u)
			}
		}
	}
	d.noticed[user] = now
	return true
}

func (d *SlackDispatcher) now() time.Time {
	if d.Now != nil {
		return d.Now()
	}
	return time.Now()
}

type slackEdit struct {
	Channel, TS, Fallback string
	Blocks                json.RawMessage
}

// Handle processes one tap and reports whether an answer was accepted. A tap
// that is refused is answered with an ephemeral notice to the tapper; one that
// is accepted with the edit of the message (result line, buttons removed). It
// is safe to call concurrently from several processes; the state lock makes
// acceptance single-use.
func (d *SlackDispatcher) Handle(ctx context.Context, t slack.Tap) (accepted bool) {
	ctx = context.WithoutCancel(ctx)
	id, choice, ok := ParseCallbackData(t.ActionID)
	if !ok || (t.Value != "" && t.Value != t.ActionID) {
		d.notice(ctx, t, noticeExpired)
		return false
	}
	if t.UserID == "" || !slices.Contains(d.Allowed, t.UserID) || t.MessageTS == "" || t.ChannelID == "" || t.ChannelID != d.Channel {
		d.Log.Info("reply refused", "id", id, "reason", "not-allowed", "user", t.UserID)
		d.notice(ctx, t, noticeDenied)
		return false
	}

	msg := noticeExpired
	var job *slackEdit
	var fj *flowJob
	var kind, tool, session, inputHash string
	now := d.now()
	err := d.Store.Update(func(s *state.State) error {
		r, found := s.Pending[id]
		switch {
		case !found || r.Slack == nil:
		case r.Answer != nil:
			msg = noticeAnswered
		case r.Resolved != "" || !now.Before(r.Expires):
		case r.Flow != nil:
			var toast string
			fj, toast = d.flowTap(&r, id, t, choice, now)
			if fj != nil {
				kind, tool, session, inputHash = r.Kind, r.Tool, r.SessionID, r.InputHash
				s.Pending[id] = r
			} else {
				msg = slackNotice[toast]
			}
		case r.Slack.TS != t.MessageTS || r.Slack.Channel != t.ChannelID:
		case !slices.Contains(r.Slack.AllowedUsers, t.UserID) || r.Slack.AuthChannel != t.ChannelID:
			// The request carries the authorization of the process that
			// created it; the leading process's own configuration may differ.
			msg = noticeDenied
		case !ValidChoice(r.Kind, choice):
		case !optionInRange(r, choice):
			msg = noticeDenied
		default:
			r.Answer = &state.Answer{Choice: choice, ByID: t.UserID, At: now, Channel: state.ChannelSlack}
			blocks, fb := slack.Closing(r.Slack.Blocks, r.Slack.Fallback, ResultLine(r.Kind, choice, now))
			job = &slackEdit{Channel: r.Slack.Channel, TS: r.Slack.TS, Blocks: blocks, Fallback: fb}
			r.DropText()
			kind, tool, session, inputHash = r.Kind, r.Tool, r.SessionID, r.InputHash
			s.Pending[id] = r
		}
		return nil
	})
	if err != nil {
		d.Log.Error("record reply", "id", id, "err", err)
		d.notice(ctx, t, noticeRetry)
		return false
	}
	if fj != nil {
		d.Log.Info("reply", "id", id, "kind", kind, "tool", tool, "choice", choice, "user", t.UserID,
			"session", prefix(session, 8), "input_hash", prefix(inputHash, 12), "message", t.MessageTS, "channel", "slack")
		d.runFlowJob(ctx, id, fj)
		return fj.answered
	}
	if job == nil {
		d.Log.Info("reply refused", "id", id, "reason", msg, "user", t.UserID)
		d.notice(ctx, t, msg)
		return false
	}
	d.Log.Info("reply", "id", id, "kind", kind, "tool", tool, "choice", choice, "user", t.UserID,
		"session", prefix(session, 8), "input_hash", prefix(inputHash, 12), "message", t.MessageTS, "channel", "slack")
	ectx, cancel := context.WithTimeout(ctx, apiTimeout)
	defer cancel()
	if err := d.API.UpdateMessage(ectx, job.Channel, job.TS, job.Blocks, job.Fallback); err != nil {
		d.Log.Error("edit message", "id", id, "err", err)
	}
	return true
}

func (d *SlackDispatcher) notice(ctx context.Context, t slack.Tap, text string) {
	// A redelivered envelope was already processed; its notice went out then.
	if t.Retry || t.ChannelID == "" || t.UserID == "" || !d.allowNotice(t.UserID) {
		return
	}
	nctx, cancel := context.WithTimeout(ctx, apiTimeout)
	defer cancel()
	if err := d.API.PostEphemeral(nctx, t.ChannelID, t.UserID, text); err != nil {
		d.Log.Error("post ephemeral", "err", err)
	}
}

// flowTap applies a tap to a request with a question flow, inside the state
// update. It returns nil and the refusal toast when the tap is refused.
func (d *SlackDispatcher) flowTap(r *state.PendingRequest, id string, t slack.Tap, choice string, now time.Time) (*flowJob, string) {
	idx := postedIndex(r.Flow.Posted, state.ChannelSlack, t.ChannelID, t.MessageTS)
	if idx < 0 {
		return nil, unknownMessageToast(*r.Flow, choice)
	}
	if !slices.Contains(r.Slack.AllowedUsers, t.UserID) || r.Slack.AuthChannel != t.ChannelID {
		return nil, toastDenied
	}
	m := r.Flow.Posted[idx]
	nf, res, toast := applyTap(*r.Flow, m, choice, state.ChannelSlack)
	if toast != "" {
		return nil, toast
	}
	fj := &flowJob{step: m.Step, chatID: m.ChatID, messageID: m.MessageID}
	switch {
	case res.Answered:
		fj.blocks, fj.text = slack.Closing(m.Blocks, m.Text, answeredLine(res.Answer, now))
		fj.answered = true
		nf.Posted[idx].Blocks, nf.Posted[idx].Text, nf.Posted[idx].Closed = fj.blocks, fj.text, true
		if res.Complete {
			r.Answer = &state.Answer{Choice: ChoiceComplete, ByID: t.UserID, At: now, Channel: state.ChannelSlack}
		}
	case res.Refresh:
		// Redraw with the Other button exactly when the posted message had it.
		other := hasAction(m.Blocks, CallbackData(id, qflow.EncodeChoice(qflow.Event{Kind: qflow.EvOther, Step: m.Step})))
		v := qflow.View(nf, m.Step, false, other, channel.MessageLimit, SlackMaxLabel)
		blocks, err := slack.WithButtons(m.Blocks, slackButtons(id, v))
		if err != nil {
			return nil, toastInvalid
		}
		fj.blocks, fj.text, fj.refresh = blocks, m.Text, true
		nf.Posted[idx].Blocks = blocks
	case res.Prompt:
		fj.prompt = true // the thread hint arrives with typed Slack answers
	}
	r.Flow = &nf
	return fj, ""
}

// runFlowJob performs the Slack edit of an accepted flow event.
func (d *SlackDispatcher) runFlowJob(ctx context.Context, id string, fj *flowJob) {
	if fj.prompt {
		return
	}
	ectx, cancel := context.WithTimeout(ctx, apiTimeout)
	defer cancel()
	if err := d.API.UpdateMessage(ectx, fj.chatID, fj.messageID, fj.blocks, fj.text); err != nil {
		d.Log.Error("edit message", "id", id, "err", err)
		if fj.answered {
			reopen(d.Store, d.Log, id, state.ChannelSlack, fj.chatID, fj.messageID)
		}
	}
}

// hasAction reports whether blocks hold a button whose action_id is id.
func hasAction(blocks json.RawMessage, id string) bool {
	var all []struct {
		Type     string `json:"type"`
		Elements []struct {
			ActionID string `json:"action_id"`
		} `json:"elements"`
	}
	if json.Unmarshal(blocks, &all) != nil {
		return false
	}
	for _, b := range all {
		if b.Type != "actions" {
			continue
		}
		for _, e := range b.Elements {
			if e.ActionID == id {
				return true
			}
		}
	}
	return false
}
