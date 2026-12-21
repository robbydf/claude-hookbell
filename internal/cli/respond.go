package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/signal"
	"sync"
	"time"

	"github.com/robbydf/claude-hookbell/internal/channel"
	"github.com/robbydf/claude-hookbell/internal/channel/telegram"
	"github.com/robbydf/claude-hookbell/internal/config"
	"github.com/robbydf/claude-hookbell/internal/event"
	"github.com/robbydf/claude-hookbell/internal/filter"
	"github.com/robbydf/claude-hookbell/internal/idle"
	"github.com/robbydf/claude-hookbell/internal/install"
	"github.com/robbydf/claude-hookbell/internal/logx"
	"github.com/robbydf/claude-hookbell/internal/reply"
	"github.com/robbydf/claude-hookbell/internal/reply/qflow"
	"github.com/robbydf/claude-hookbell/internal/state"
)

const (
	kindRespond  = "respond"   // PermissionRequest hook: waits for a phone answer
	kindToolDone = "tool-done" // PostToolUse hook: the terminal answered
)

// sendOthers delivers the plain alert to the channels that take no part in replies; tests
// replace it to inject failures.
var sendOthers = sendAll

// replyTiming is the wait-loop timing; tests shorten it.
var replyTiming = reply.DefaultTiming()

// pollClientTimeout must exceed the getUpdates long-poll (10s).
const pollClientTimeout = 25 * time.Second

// runRespond is the PermissionRequest hook. Unlike every other hook it runs
// in the hook process itself (no detach) and may print a decision to stdout.
// On any error it prints nothing, so the terminal dialog decides.
func runRespond(cfg config.Config, log *logx.Logger, stdin io.Reader, stdout io.Writer) {
	// SIGINT/SIGTERM/SIGHUP mean the terminal answered (or Claude's timeout hit).
	ctx, stop := signal.NotifyContext(context.Background(), termSignals...)
	defer stop()
	out := respond(ctx, cfg, log, stdin)
	if len(out) > 0 {
		_, _ = stdout.Write(append(out, '\n'))
	}
}

// respond does everything except the signal handling and the printing, and
// returns the decision JSON to print (nil for "no decision"). ctx is cancelled
// when the terminal won the race.
func respond(ctx context.Context, cfg config.Config, log *logx.Logger, stdin io.Reader) []byte {
	if !cfg.RepliesActive() {
		drainInput(stdin)
		log.Debug("replies not active")
		return nil
	}
	st := replyStore(cfg, log)
	if st == nil {
		drainInput(stdin)
		return nil
	}
	// Prove the hook is wired up before anything can make it exit early (not
	// away, disabled kind, bad input): the legacy alerts rely on this.
	if err := st.Update(func(s *state.State) error { s.RespondSeen = time.Now(); return nil }); err != nil {
		log.Error("record respond hook run", "err", err)
	}
	in, err := readInput(stdin)
	if err != nil {
		log.Error("parse hook input", "kind", kindRespond, "err", err)
		return nil
	}
	if in.ToolName == "" {
		log.Error("respond hook input has no tool_name")
		return nil
	}
	kind := reply.KindFor(in.ToolName)
	if !cfg.Events.Enabled(string(kind)) {
		log.Debug("suppressed", "kind", string(kind), "reason", "disabled")
		return nil
	}
	hookStart := time.Now()
	now := hookStart

	// Not away: the terminal dialog is in front of the user. Min duration and
	// dedupe do not apply to a request that blocks Claude. With holding on,
	// wait here (the terminal dialog stays live) until the user goes away.
	det := idleDetector()
	d := filter.Away(ctx, cfg, det)
	var holdID string
	var heldFor time.Duration
	if !d.Send && d.Reason == filter.ReasonUserActive && filter.HoldEnabled(cfg) && in.SessionID != "" {
		d, holdID, heldFor = holdRespond(ctx, cfg, log, st, det, in, kind, hookStart)
		if d.Send {
			now = time.Now()
		}
	}
	if !d.Send {
		log.Debug("suppressed", "kind", string(kind), "reason", d.Reason)
		return nil
	}
	if holdID != "" {
		// Release the placeholder: from here it behaves like ReserveID's.
		var answered bool
		if err := st.Update(func(s *state.State) error {
			p, ok := s.Pending[holdID]
			if !ok || p.Resolved != "" {
				answered = true
				delete(s.Pending, holdID)
				return nil
			}
			s.Pending[holdID] = state.PendingRequest{ID: holdID, Created: now, Expires: now, Resolved: state.ResolvedExpired}
			return nil
		}); err != nil {
			log.Error("release hold", "err", err)
			return nil
		}
		if answered {
			log.Debug("suppressed", "kind", string(kind), "reason", "answered")
			return nil
		}
	}
	var rd filter.Decision
	if err := st.Update(func(s *state.State) error {
		if rd = filter.CheckRate(cfg, s, now); rd.Send {
			filter.RecordSend(s, now)
		}
		return nil
	}); err != nil {
		log.Error("update state", "err", err)
		return nil
	}
	if !rd.Send {
		log.Debug("suppressed", "kind", string(kind), "reason", rd.Reason)
		if holdID != "" {
			_ = st.Update(func(s *state.State) error { delete(s.Pending, holdID); return nil })
		}
		return nil
	}

	sctx, scancel := context.WithTimeout(ctx, deliverDeadline)
	a := event.Build(kind, in, now)
	if heldFor > cfg.Noise.AwayIdleThreshold.D() {
		a.HeldFor = heldFor
	}
	enrichAlert(sctx, st, cfg, &a, in.TranscriptPath)
	switch kind {
	case event.KindPermission:
		a.Message = "Claude needs your permission to use " + in.ToolName
	case event.KindPlan:
		a.Message = "Claude has a plan ready for review"
	case event.KindQuestion:
		a.Message = "Claude has a question for you"
	}

	hc, err := newHTTPClient(cfg, func(m string) { log.Info("CA bundle", "warning", m) })
	if err != nil {
		scancel()
		log.Error("http client (check ca_bundle)", "err", err)
		return nil
	}
	longCfg := cfg
	longCfg.General.HTTPTimeout = config.Duration(pollClientTimeout)
	lhc, err := newHTTPClient(longCfg, nil)
	if err != nil {
		scancel()
		log.Error("http client (check ca_bundle)", "err", err)
		return nil
	}

	// Which channels can take part in replies: those that are configured for
	// it and whose secrets resolve. Every other enabled channel gets the plain
	// alert.
	var tg *telegram.Notifier
	var chatID int64
	if cfg.TelegramRepliesActive() {
		chatID, _ = cfg.ChatIDInt()
		if tg, err = buildTelegram(cfg, secretStore(), lhc); err != nil {
			log.Error("telegram", "err", err)
			tg = nil
		}
	}
	var sl *slackReply
	if cfg.SlackRepliesActive() {
		if sl, err = newSlackReply(cfg, secretStore(), st, hc, lhc, log); err != nil {
			log.Error("slack replies unavailable; sending the plain alert", "err", err)
			sl = nil
		}
	}
	// With neither channel usable (a missing secret, say) every enabled
	// channel gets the plain alert below and nothing waits.

	// Other channels get the plain alert, concurrently.
	var others []string
	for _, n := range enabledChannels(cfg) {
		if (n == "telegram" && tg != nil) || (n == "slack" && sl != nil) {
			continue
		}
		others = append(others, n)
	}
	otherDone := make(chan struct{})
	var otherRes []sendResult
	go func() {
		defer close(otherDone)
		// A panic here would take the whole hook process down (exit 2 denies
		// the tool); the other channels' alerts are lost, nothing else.
		defer func() {
			if p := recover(); p != nil {
				log.Error("panic sending to other channels", "panic", fmt.Sprint(p))
				otherRes = nil
			}
		}()
		if len(others) > 0 {
			otherRes = sendOthers(sctx, cfg, a, others, hc)
		}
	}()

	id := holdID
	if err := st.Update(func(s *state.State) error {
		if id == "" {
			id = reply.ReserveID(s, now)
		}
		return nil
	}); err != nil {
		scancel()
		<-otherDone
		log.Error("reserve request id", "err", err)
		return nil
	}

	// A question is answered one step at a time on every reply channel above
	// content level minimal (a flow); the others, and a question that cannot
	// be shown, get the plain "answer in the app/terminal" message.
	var tgCh *reply.TelegramChannel
	var slCh *reply.SlackChannel
	if tg != nil {
		tgCh = &reply.TelegramChannel{Store: st, TG: tg, Log: log, ReqID: id, Level: levelOf(cfg, "telegram"),
			Disp: &reply.Dispatcher{Store: st, TG: tg, ChatID: chatID, Allowed: cfg.AllowedTelegramUsers(), Log: log}}
	}
	if sl != nil {
		slCh = sl.flowChannel(log, cfg, id, levelOf(cfg, "slack"))
	}
	var flow *qflow.Flow
	if kind == event.KindQuestion {
		// Other is never offered at minimal, so no scopes are needed there.
		if slCh != nil && slCh.Level != channel.LevelMinimal {
			sl.probeScopes(sctx, cfg.General.HTTPTimeout.D(), log)
		}
		flow = questionFlow(in, tgCh, slCh)
	}

	// A channel that could not show every step as sent would drop the answers
	// given so far at the later step, so it takes no part in the flow.
	tgFlow := flow != nil && tgCh != nil && tgCh.Level != channel.LevelMinimal && flowFits(tgCh, a, *flow)
	slFlow := flow != nil && slCh != nil && slCh.Level != channel.LevelMinimal && flowFits(slCh, a, *flow)
	if flow != nil && tgCh != nil && tgCh.Level != channel.LevelMinimal && !tgFlow ||
		flow != nil && slCh != nil && slCh.Level != channel.LevelMinimal && !slFlow {
		log.Info("a question step does not fit; sending the plain alert there")
	}

	// The interactive messages go out concurrently.
	var tgSent, slSent replySent
	var sendWG sync.WaitGroup
	if tg != nil {
		sendWG.Add(1)
		go func() {
			defer sendWG.Done()
			defer func() {
				if p := recover(); p != nil {
					log.Error("panic sending to telegram", "panic", fmt.Sprint(p))
					tgSent = replySent{err: errors.New("panic")}
				}
			}()
			if tgFlow {
				var tooLong bool
				if tgSent, tooLong = postStep0(sctx, cfg, log, tgCh, a, *flow); !tooLong {
					return
				}
			}
			tgSent = sendTelegramReply(sctx, cfg, log, tg, a, in, kind, id)
		}()
	}
	if sl != nil {
		sendWG.Add(1)
		go func() {
			defer sendWG.Done()
			defer func() {
				if p := recover(); p != nil {
					log.Error("panic sending to slack", "panic", fmt.Sprint(p))
					slSent = replySent{err: errors.New("panic")}
				}
			}()
			if slFlow {
				var tooLong bool
				if slSent, tooLong = postStep0(sctx, cfg, log, slCh, a, *flow); !tooLong {
					return
				}
			}
			slSent = sl.send(sctx, cfg, log, a, in, kind, id)
		}()
	}
	sendWG.Wait()

	var recs []state.MessageRecord
	for _, s := range []replySent{tgSent, slSent} {
		if s.sent {
			recs = append(recs, messageRecord(a, s.ref))
		}
	}

	req := state.PendingRequest{
		ID: id, SessionID: in.SessionID, Kind: string(kind), Tool: in.ToolName,
		InputHash: reply.InputHash(in.ToolInput), Created: now, Expires: respondExpires(cfg, hookStart, now),
	}
	var channels []reply.Channel
	if flow != nil {
		f := flow.Clone()
		if tgSent.posted != nil {
			f.Posted = append(f.Posted, *tgSent.posted)
			req.AllowedUsers, req.AuthChatID = cfg.AllowedTelegramUsers(), chatID
			channels = append(channels, tgCh)
		}
		if slSent.posted != nil {
			f.Posted = append(f.Posted, *slSent.posted)
			// Only the authorization: Channel and TS stay empty so the legacy
			// (pre-flow) tap path, of this or an older binary, never matches.
			req.Slack = &state.SlackMessage{AuthChannel: cfg.Channels.Slack.Channel, AllowedUsers: cfg.AllowedSlackUsers()}
			channels = append(channels, slCh)
		}
		if len(channels) > 0 {
			req.Flow = &f
		}
	} else if tgSent.waiting() {
		req.ChatID, req.MessageID, req.Text = tgSent.ref.ChatID, tgSent.ref.MessageID, tgSent.text
		req.AllowedUsers, req.AuthChatID = cfg.AllowedTelegramUsers(), chatID
		req.Options = tgSent.options
		channels = append(channels, &reply.TelegramChannel{
			Store: st, TG: tg, Log: log, ChatID: req.ChatID, MessageID: req.MessageID, Text: req.Text,
			Disp: &reply.Dispatcher{Store: st, TG: tg, ChatID: chatID, Allowed: cfg.AllowedTelegramUsers(), Log: log},
		})
	}
	if flow == nil && slSent.waiting() {
		req.Slack = &state.SlackMessage{Channel: slSent.ref.ChatID, TS: slSent.ref.MessageID,
			Blocks: slSent.blocks, Fallback: slSent.text, AuthChannel: cfg.Channels.Slack.Channel,
			AllowedUsers: cfg.AllowedSlackUsers()}
		req.Options = slSent.options
		channels = append(channels, sl.channel(log, req.Slack, cfg))
	}
	waiting := len(channels) > 0
	// The ID was reserved with a placeholder: fill it in, or drop it.
	if err := st.Update(func(s *state.State) error {
		if waiting {
			s.Pending[id] = req
		} else {
			delete(s.Pending, id)
		}
		return nil
	}); err != nil {
		log.Error("store pending request", "err", err)
		waiting = false
	}
	<-otherDone
	scancel()
	for _, r := range otherRes {
		if r.Err != nil {
			log.Error("send failed", "channel", r.Name, "kind", string(kind), "err", r.Err)
			continue
		}
		if r.Ref.MessageID != "" {
			recs = append(recs, messageRecord(a, r.Ref))
		}
	}
	if len(recs) > 0 {
		if err := st.Update(func(s *state.State) error {
			s.Messages = append(s.Messages, recs...)
			return nil
		}); err != nil {
			log.Error("persist message refs", "err", err)
		}
	}
	if !waiting {
		return nil
	}

	w := &reply.Waiter{ID: id, Expires: req.Expires, Channels: channels, Store: st, LockDir: st.Path(), Log: log, Timing: replyTiming,
		FlowMode: req.Flow != nil, Alert: a}
	out := w.Wait(ctx)
	log.Debug("reply wait ended", "id", id, "resolved", out.Resolved)
	if out.Resolved != state.ResolvedPhone || out.Answer == nil {
		return nil
	}
	var dec []byte
	if req.Flow != nil {
		// Built only from the flow as settled in state, never from req.
		if out.Answer.Choice != reply.ChoiceComplete || out.Flow == nil {
			return nil
		}
		dec, err = reply.DecisionAnswers(in.ToolInput, *out.Flow)
	} else {
		dec, err = reply.Decision(kind, in.ToolInput, out.Answer.Choice)
	}
	if err != nil {
		log.Error("build decision", "id", id, "err", err)
		return nil
	}
	log.Info("decision emitted", "id", id, "choice", out.Answer.Choice, "channel", out.Answer.Via())
	return dec
}

// levelOf is a channel's configured content level (minimal when unreadable).
func levelOf(cfg config.Config, name string) channel.Level {
	lvl, err := channel.ParseLevel(cfg.LevelFor(name))
	if err != nil {
		return channel.LevelMinimal
	}
	return lvl
}

// questionFlow builds the question flow of an AskUserQuestion request for the
// reply channels above content level minimal, or returns nil when there is
// none or a question cannot be shown on them (D17): the call then goes to the
// terminal.
func questionFlow(in event.HookInput, tgCh *reply.TelegramChannel, slCh *reply.SlackChannel) *qflow.Flow {
	f, ok := reply.FlowOf(in.ToolInput)
	if !ok {
		return nil
	}
	otherOK, some := false, false
	maxLabel := reply.SlackMaxLabel
	if tgCh != nil && tgCh.Level != channel.LevelMinimal {
		some, otherOK = true, otherOK || tgCh.OtherOK()
		maxLabel = min(maxLabel, reply.TelegramMaxLabel)
	}
	if slCh != nil && slCh.Level != channel.LevelMinimal {
		some, otherOK = true, otherOK || slCh.OtherOK()
	}
	if !some || !qflow.MarkFit(&f, channel.MessageLimit, maxLabel, otherOK) {
		return nil
	}
	return &f
}

// flowFits reports whether every step of f fits ch as it would be sent.
func flowFits(ch reply.Channel, a event.Alert, f qflow.Flow) bool {
	for i := range f.Questions {
		if !ch.Fits(a, f, i) {
			return false
		}
	}
	return true
}

// postStep0 posts the first question of a flow. tooLong reports a step that
// does not fit the channel's limits: the caller then sends the plain message.
func postStep0(ctx context.Context, cfg config.Config, log *logx.Logger, ch reply.Channel, a event.Alert, f qflow.Flow) (sent replySent, tooLong bool) {
	pctx, cancel := context.WithTimeout(ctx, cfg.General.HTTPTimeout.D())
	defer cancel()
	m, err := ch.Post(pctx, a, f, 0)
	if err != nil {
		if errors.Is(err, telegram.ErrTooLong) || telegram.IsTooLong(err) || slackRejected(err) {
			log.Info("question does not fit; sending the plain alert", "channel", ch.Name())
			return replySent{}, true
		}
		log.Error("send failed", "channel", ch.Name(), "kind", string(event.KindQuestion), "err", err)
		return replySent{err: err}, false
	}
	m.Step, m.Channel = 0, ch.Name()
	return replySent{ref: channel.MessageRef{Channel: m.Channel, ChatID: m.ChatID, MessageID: m.MessageID},
		posted: &m, interactive: true, sent: true}, false
}

// replySent is the outcome of sending a request's message to one channel.
type replySent struct {
	posted      *qflow.PostedMsg // the first step of a question flow
	ref         channel.MessageRef
	text        string          // the sent text (Telegram HTML) or fallback text (Slack)
	blocks      json.RawMessage // Slack only
	options     int             // number of answer buttons of a question
	interactive bool            // whether a phone answer can come back
	sent        bool
	err         error
}

// waiting reports whether the message is on the channel and can be answered.
func (s replySent) waiting() bool { return s.sent && s.interactive }

// sendTelegramReply sends the request's message to Telegram, falling back to
// the deny-only form when the review does not fit one message.
func sendTelegramReply(ctx context.Context, cfg config.Config, log *logx.Logger, tg *telegram.Notifier, a event.Alert, in event.HookInput, kind event.Kind, id string) replySent {
	lvl, err := channel.ParseLevel(cfg.LevelFor("telegram"))
	if err != nil {
		lvl = channel.LevelMinimal
	}
	primary, fallback := telegramMessage(a, in, kind, lvl, id)
	tctx, tcancel := context.WithTimeout(ctx, cfg.General.HTTPTimeout.D())
	defer tcancel()
	ref, text, serr := tg.SendWith(tctx, primary.alert, lvl, primary.opts)
	plan := primary
	if errors.Is(serr, telegram.ErrTooLong) || telegram.IsTooLong(serr) {
		ref, text, serr = tg.SendWith(tctx, fallback.alert, lvl, fallback.opts)
		plan = fallback
	}
	if serr != nil {
		log.Error("send failed", "channel", "telegram", "kind", string(kind), "err", serr)
		return replySent{err: serr}
	}
	return replySent{ref: ref, text: text, options: len(plan.opts.Keyboard), interactive: plan.interactive, sent: true}
}

// replyPlan is one way to send a request to Telegram.
type replyPlan struct {
	alert       event.Alert
	opts        telegram.SendOptions
	interactive bool // whether a phone answer can come back
}

// Footers of messages that offer no approval.
const (
	footerTooLong  = "Too long to review here — approve in the app/terminal"
	footerTerminal = "Answer in the app/terminal"
)

func footerNeedFull(channelName string) string {
	return `Set content_level = "full" for ` + channelName + ` to approve from your phone`
}

// telegramMessage prepares how a request is sent. primary is tried first;
// fallback is used when primary turns out not to fit one message untruncated.
//
// Permissions and plans offer Allow/Approve only at content level full and
// only when the whole command, plan or tool input is shown without cutting;
// otherwise the only button is the safe one (Deny / Keep planning). Questions
// go out as a flow (questionFlow, reply.Channel.Post); here they only get the
// "answer in the app/terminal" message.
func telegramMessage(a event.Alert, in event.HookInput, kind event.Kind, lvl channel.Level, id string) (primary, fallback replyPlan) {
	data := func(choice string) string { return reply.CallbackData(id, choice) }
	switch kind {
	case event.KindPermission, event.KindPlan:
		allow, deny := "✅ Allow", "❌ Deny"
		if kind == event.KindPlan {
			allow, deny = "✅ Approve", "✏️ Keep planning"
		}
		safe := func(footer string) replyPlan {
			return replyPlan{a, telegram.SendOptions{
				Keyboard: [][]telegram.Button{{{Text: deny, Data: data(reply.ChoiceDeny)}}}, Footer: footer,
			}, true}
		}
		fallback = safe(footerTooLong)
		if lvl != channel.LevelFull {
			p := safe(footerNeedFull("Telegram"))
			return p, p
		}
		rv, ok := reply.Reviewable(in.ToolName, in.ToolInput)
		if !ok {
			return fallback, fallback
		}
		if why := rv.Misleading(); why != "" {
			p := safe(why)
			return p, p
		}
		return replyPlan{a, telegram.SendOptions{
			Keyboard: [][]telegram.Button{{
				{Text: allow, Data: data(reply.ChoiceAllow)},
				{Text: deny, Data: data(reply.ChoiceDeny)},
			}},
			Review: &telegram.Review{Warnings: rv.Warnings, Description: rv.Description, Content: rv.Content, Notes: rv.Notes},
		}, true}, fallback
	}

	// Questions are sent as a flow (see questionFlow); this is the message
	// for a question that cannot be answered here.
	terminal := replyPlan{a, telegram.SendOptions{Footer: footerTerminal}, false}
	return terminal, terminal
}

// replyStore opens the state directory for replies, or returns nil (and logs
// why) when it cannot be trusted: replies are then inactive.
func replyStore(cfg config.Config, log *logx.Logger) *state.Store {
	if !cfg.RepliesActive() {
		return nil
	}
	st, err := state.ReplyStore()
	if err != nil {
		log.Error("replies inactive: state directory is not usable", "err", err)
		return nil
	}
	return st
}

func messageRecord(a event.Alert, r channel.MessageRef) state.MessageRecord {
	return state.MessageRecord{SessionID: a.SessionID, Kind: string(a.Kind), Channel: r.Channel,
		ChatID: r.ChatID, MessageID: r.MessageID, Time: time.Now()}
}

// resolveSession marks every open request of the session as answered in the
// terminal: the session moved on (turn ended or a new prompt), so none of them
// can still be waiting for an answer. Cheap; does nothing without requests.
func resolveSession(cfg config.Config, log *logx.Logger, sessionID string, now time.Time) {
	if !cfg.RepliesActive() || sessionID == "" {
		return
	}
	var ids []string
	st := replyStore(cfg, log)
	if st == nil {
		return
	}
	err := st.Update(func(s *state.State) error {
		ids = reply.ResolveSession(s, sessionID, now)
		return nil
	})
	if err != nil {
		log.Error("update state", "kind", "resolve-session", "err", err)
		return
	}
	if len(ids) > 0 {
		log.Debug("session moved on; resolved open requests", "ids", ids)
	}
}

// runToolDone is the PostToolUse and PostToolUseFailure hook: the tool ran
// (or failed), so whoever answered, the phone buttons of a matching waiting
// request are stale. It marks that request
// as answered in the terminal; its respond process then cleans up. It prints
// nothing.
func runToolDone(cfg config.Config, log *logx.Logger, h event.Host, stdin io.Reader) {
	replies := cfg.RepliesActive()
	hold := filter.HoldEnabled(cfg)
	if !replies && !hold {
		drainInput(stdin)
		return
	}
	in, err := readHostInput(stdin, h)
	if err != nil {
		log.Error("parse hook input", "kind", kindToolDone, "err", err)
		return
	}
	if hold {
		recordToolDone(cfg, log, in)
	}
	if !replies || h != event.HostClaude {
		// Non-Claude hosts have no pending phone requests to mark.
		return
	}
	var id string
	var found bool
	st := replyStore(cfg, log)
	if st == nil {
		return
	}
	err = st.Update(func(s *state.State) error {
		id, found = reply.MarkTerminal(s, in.SessionID, in.ToolName, reply.InputHash(in.ToolInput), time.Now())
		return nil
	})
	if err != nil {
		log.Error("update state", "kind", kindToolDone, "err", err)
		return
	}
	if found {
		log.Debug("answered in terminal", "id", id, "tool", in.ToolName)
	}
}

// recordToolDone tells held alerts that a tool call of the session finished,
// which means a prompt about it was answered. AskUserQuestion and ExitPlanMode
// are always recorded (rare, and an answer can land before the holder starts);
// other tools only while some alert of the session is held, so ordinary tool
// calls do not rewrite the state file.
func recordToolDone(cfg config.Config, log *logx.Logger, in event.HookInput) {
	if in.SessionID == "" || in.ToolName == "" {
		return
	}
	st := state.OpenDefault()
	always := in.ToolName == reply.ToolAskUserQuestion || in.ToolName == reply.ToolExitPlanMode
	if !always {
		snap, err := st.Read()
		if err != nil || !snap.HeldSession(in.SessionID, cfg.Noise.HoldWhileActiveTimeout.D(), time.Now()) {
			return
		}
	}
	err := st.Update(func(s *state.State) error {
		s.AddToolDone(in.SessionID, in.ToolName, time.Now())
		return nil
	})
	if err != nil && !errors.Is(err, state.ErrNoCacheDir) {
		log.Error("record tool done", "err", err)
	}
}

// respondHookTimeout is how long Claude Code lets the PermissionRequest hook
// run (see install.RespondTimeout).
const respondHookTimeout = time.Duration(install.RespondTimeout) * time.Second

// respondMargin is kept free at the end of the hook timeout, so the request is
// closed (its message edited) before Claude Code kills the hook.
const respondMargin = 60 * time.Second

// respondExpires is when a request sent at now stops waiting: replies.timeout
// from now, but never past the hook's own timeout (minus a margin).
func respondExpires(cfg config.Config, hookStart, now time.Time) time.Time {
	exp := now.Add(cfg.Replies.Timeout.D())
	if limit := hookStart.Add(respondHookTimeout - respondMargin); exp.After(limit) {
		exp = limit
	}
	return exp
}

// respondHoldBound is how long respond may hold a request: the configured
// hold timeout, but short enough to leave a useful reply window
// (min(replies.timeout, 5m)) before the hook's own timeout.
func respondHoldBound(cfg config.Config) time.Duration {
	window := cfg.Replies.Timeout.D()
	if window > 5*time.Minute {
		window = 5 * time.Minute
	}
	bound := cfg.Noise.HoldWhileActiveTimeout.D()
	if max := respondHookTimeout - respondMargin - window; bound > max {
		bound = max
	}
	return bound
}

// holdWaitCtx waits d, or less when ctx ends first; false means ctx ended.
func holdWaitCtx(ctx context.Context, d time.Duration) bool {
	if holdSleep != nil {
		holdSleep(d)
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// holdRespond holds a permission, question or plan request while the user is
// active. The terminal dialog stays live meanwhile; a terminal answer ends the
// wait through ctx (SIGTERM and friends), and, for platforms without those
// signals, through a placeholder Pending request that the tool-done,
// finished and turn-start hooks resolve like a real one. It returns the
// decision (Send when the user went away), the placeholder's ID (to reuse as
// the request ID when sending) and how long it held.
func holdRespond(ctx context.Context, cfg config.Config, log *logx.Logger, st *state.Store, det idle.Detector, in event.HookInput, kind event.Kind, hookStart time.Time) (filter.Decision, string, time.Duration) {
	bound := respondHoldBound(cfg)
	if bound <= 0 {
		log.Info("not holding: replies.timeout leaves no room before the hook timeout")
		return filter.Decision{Reason: filter.ReasonUserActive}, "", 0
	}
	hash := reply.InputHash(in.ToolInput)
	start := holdClock()
	var id string
	if err := st.Update(func(s *state.State) error {
		// Another live hold of the same session and tool (parallel calls) must
		// keep its placeholder; one left by a killed hook expires on its own
		// (tool-done ignores expired requests) and Prune removes it.
		id = reply.ReserveID(s, start)
		s.Pending[id] = state.PendingRequest{
			ID: id, SessionID: in.SessionID, Kind: string(kind), Tool: in.ToolName, InputHash: hash,
			Created: start, Expires: start.Add(bound + respondMargin),
		}
		return nil
	}); err != nil {
		log.Debug("not holding", "err", err)
		return filter.Decision{Reason: filter.ReasonUserActive}, "", 0
	}
	drop := func() { _ = st.Update(func(s *state.State) error { delete(s.Pending, id); return nil }) }
	log.Debug("held", "kind", string(kind), "bound", bound.String())

	deadline := start.Add(bound)
	for {
		if !holdWaitCtx(ctx, holdPoll) {
			drop()
			return filter.Decision{Reason: "terminal"}, "", 0
		}
		now := holdClock()
		if !now.Before(deadline) {
			log.Info("hold-timeout: alert dropped, you were active the whole time", "kind", string(kind), "timeout", bound.String())
			drop()
			return filter.Decision{Reason: "hold-timeout"}, "", 0
		}
		snap, err := st.Read()
		if err != nil {
			log.Error("read state while holding", "err", err)
			drop()
			return filter.Decision{Reason: "hold-state"}, "", 0
		}
		if p, ok := snap.Pending[id]; !ok || p.Resolved != "" {
			// The terminal answered (tool-done), or the session moved on.
			drop()
			return filter.Decision{Reason: "answered"}, "", 0
		}
		pctx, cancel := context.WithTimeout(ctx, holdProbeTimeout)
		d := filter.Away(pctx, cfg, det)
		cancel()
		if d.Send {
			return d, id, now.Sub(start)
		}
	}
}
