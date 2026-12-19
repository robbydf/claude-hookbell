package reply

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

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
	toastRetry: noticeRetry, toastPicksChanged: toastPicksChanged,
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
	var flowNotice string // a refusal that still redraws the message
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
			flowNotice = toast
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
		if flowNotice != "" {
			d.notice(ctx, t, slackNotice[flowNotice])
		}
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
	// Only a live message is checked: a stale tap gets the stale toast below.
	if ev, ok := qflow.DecodeChoice(choice); ok && ev.Kind == qflow.EvOther &&
		ev.Step == r.Flow.Step && !m.Closed && !hasAction(m.Blocks, CallbackData(id, choice)) {
		return nil, toastInvalid // this message was posted without an Other button
	}
	nf, res, toast := applyTap(*r.Flow, m, choice, state.ChannelSlack)
	if toast == toastPicksChanged {
		// Refused, but the tapped message is redrawn with the current picks.
		nf, res = nf.Clone(), qflow.Result{Refresh: true}
	} else if toast != "" {
		return nil, toast
	}
	fj := &flowJob{step: m.Step, chatID: m.ChatID, messageID: m.MessageID, total: len(r.Flow.Questions)}
	switch {
	case res.Answered:
		fj.blocks, fj.text = slack.Closing(m.Blocks, m.Text, answeredLine(capEcho(res.Answer), now))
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
		nf.Posted[idx].Picks = slices.Clone(nf.Picks)
	case res.Prompt:
		fj.prompt = true
	}
	r.Flow = &nf
	if toast != toastPicksChanged {
		toast = ""
	}
	return fj, toast
}

// runFlowJob performs the Slack edit of an accepted flow event.
func (d *SlackDispatcher) runFlowJob(ctx context.Context, id string, fj *flowJob) {
	ectx, cancel := context.WithTimeout(ctx, apiTimeout)
	defer cancel()
	if fj.prompt {
		d.sendHint(ectx, id, fj)
		return
	}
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

// sendHint posts the typing hint in the thread of the question message and
// records it, but only if the flow is still typing via Slack at that step.
func (d *SlackDispatcher) sendHint(ctx context.Context, id string, fj *flowJob) {
	text := "✍️ Reply in this thread with your answer to question " + strconv.Itoa(fj.step+1) + "/" + strconv.Itoa(fj.total) + "."
	ts, err := d.API.PostThread(ctx, fj.chatID, fj.messageID, text)
	if err != nil {
		d.Log.Error("send hint", "id", id, "err", err)
		return
	}
	err = d.Store.Update(func(s *state.State) error {
		r, ok := s.Pending[id]
		if !ok || r.Flow == nil || !r.Flow.Typing || r.Flow.TypingVia != state.ChannelSlack || r.Flow.Step != fj.step {
			return nil
		}
		f := r.Flow.Clone()
		f.Posted = append(f.Posted, qflow.PostedMsg{Step: fj.step, Channel: state.ChannelSlack, ChatID: fj.chatID, MessageID: ts, Prompt: true})
		r.Flow = &f
		s.Pending[id] = r
		return nil
	})
	if err != nil {
		d.Log.Error("record hint", "id", id, "err", err)
	}
}

// HandleThread processes a human message posted in a thread. Messages that
// are not in the thread of a known question message, or come from anyone but
// an allowed user in the configured channel, are ignored silently. It reports
// whether the text was accepted as an answer. Typed text is never logged.
func (d *SlackDispatcher) HandleThread(ctx context.Context, r slack.ThreadReply) (accepted bool) {
	ctx = context.WithoutCancel(ctx)
	if r.ThreadTS == "" || r.ChannelID == "" || r.ChannelID != d.Channel || !slices.Contains(d.Allowed, r.UserID) {
		return false
	}
	var refusal, id string
	var job *slackEdit
	now := d.now()
	err := d.Store.Update(func(s *state.State) error {
		for rid, req := range s.Pending {
			if req.Flow == nil {
				continue
			}
			qi := postedIndex(req.Flow.Posted, state.ChannelSlack, r.ChannelID, r.ThreadTS)
			if qi < 0 {
				continue
			}
			if req.Answer != nil || req.Resolved != "" || !now.Before(req.Expires) || req.Slack == nil ||
				!slices.Contains(req.Slack.AllowedUsers, r.UserID) || req.Slack.AuthChannel != r.ChannelID {
				return nil
			}
			m := req.Flow.Posted[qi]
			text := strings.TrimSpace(r.Text)
			if n := utf8.RuneCountInString(text); n > MaxTypedRunes {
				refusal = "too long (at most " + strconv.Itoa(MaxTypedRunes) + " characters)"
			} else if n == 0 {
				refusal = "empty"
			} else if reason, bad := channel.Suspicious(text); bad {
				refusal = refusalReason(reason)
			}
			if refusal != "" {
				// Only a live typing flow is worth a refusal.
				if req.Flow.Step != m.Step || !req.Flow.Typing || req.Flow.TypingVia != state.ChannelSlack {
					refusal = ""
				}
				return nil
			}
			nf, res, err := qflow.Apply(*req.Flow, qflow.Event{Kind: qflow.EvText, Step: m.Step, Text: text, Via: state.ChannelSlack})
			if err != nil || !res.Answered {
				return nil // stale or invalid: ignored silently
			}
			// slack.Closing escapes the line itself; do not escape twice.
			blocks, fb := slack.Closing(m.Blocks, m.Text, answeredLine(capEcho(res.Answer), now))
			nf.Posted[qi].Blocks, nf.Posted[qi].Text, nf.Posted[qi].Closed = blocks, fb, true
			job = &slackEdit{Channel: m.ChatID, TS: m.MessageID, Blocks: blocks, Fallback: fb}
			if res.Complete {
				req.Answer = &state.Answer{Choice: ChoiceComplete, ByID: r.UserID, At: now, Channel: state.ChannelSlack}
			}
			req.Flow = &nf
			s.Pending[rid] = req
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
		d.Log.Info("typed reply refused", "user", r.UserID, "message", r.TS)
		rctx, cancel := context.WithTimeout(ctx, apiTimeout)
		defer cancel()
		if _, err := d.API.PostThread(rctx, r.ChannelID, r.ThreadTS, "⚠️ Not accepted: "+refusal+". Reply to the prompt again."); err != nil {
			d.Log.Error("send refusal", "err", err)
		}
		return false
	}
	if id == "" {
		return false
	}
	d.Log.Info("typed reply", "id", id, "user", r.UserID, "message", r.TS, "channel", "slack")
	ectx, cancel := context.WithTimeout(ctx, apiTimeout)
	defer cancel()
	if err := d.API.UpdateMessage(ectx, job.Channel, job.TS, job.Blocks, job.Fallback); err != nil {
		d.Log.Error("edit message", "id", id, "err", err)
		reopen(d.Store, d.Log, id, state.ChannelSlack, job.Channel, job.TS)
	}
	return true
}
