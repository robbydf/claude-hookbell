package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/signal"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/robbydf/claude-hookbell/internal/channel"
	"github.com/robbydf/claude-hookbell/internal/channel/telegram"
	"github.com/robbydf/claude-hookbell/internal/config"
	"github.com/robbydf/claude-hookbell/internal/event"
	"github.com/robbydf/claude-hookbell/internal/filter"
	"github.com/robbydf/claude-hookbell/internal/logx"
	"github.com/robbydf/claude-hookbell/internal/reply"
	"github.com/robbydf/claude-hookbell/internal/state"
)

const (
	kindRespond  = "respond"   // PermissionRequest hook: waits for a phone answer
	kindToolDone = "tool-done" // PostToolUse hook: the terminal answered
)

// sendOthers delivers the plain alert to the non-Telegram channels; tests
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
	chatID, ok := cfg.ChatIDInt()
	if !ok {
		drainInput(stdin)
		log.Error("replies need a numeric channels.telegram.chat_id")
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
	now := time.Now()

	// Not away: the terminal dialog is in front of the user. Min duration and
	// dedupe do not apply to a request that blocks Claude.
	det := idleDetector()
	d := filter.Away(ctx, cfg, det)
	if !d.Send {
		log.Debug("suppressed", "kind", string(kind), "reason", d.Reason)
		return nil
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
		return nil
	}

	sctx, scancel := context.WithTimeout(ctx, deliverDeadline)
	a := event.Build(kind, in, now)
	enrichAlert(sctx, st, &a, in.TranscriptPath)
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
	tg, err := buildTelegram(cfg, secretStore(), lhc)
	if err != nil {
		scancel()
		log.Error("telegram", "err", err)
		return nil
	}

	// Other channels get the plain alert, concurrently.
	var others []string
	for _, n := range enabledChannels(cfg) {
		if n != "telegram" {
			others = append(others, n)
		}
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

	lvl, err := channel.ParseLevel(cfg.LevelFor("telegram"))
	if err != nil {
		lvl = channel.LevelMinimal
	}
	var id string
	if err := st.Update(func(s *state.State) error {
		id = reply.ReserveID(s, now)
		return nil
	}); err != nil {
		scancel()
		<-otherDone
		log.Error("reserve request id", "err", err)
		return nil
	}
	primary, fallback := telegramMessage(a, in, kind, lvl, id)
	tctx, tcancel := context.WithTimeout(sctx, cfg.General.HTTPTimeout.D())
	ref, text, serr := tg.SendWith(tctx, primary.alert, lvl, primary.opts)
	interactive := primary.interactive
	if errors.Is(serr, telegram.ErrTooLong) || telegram.IsTooLong(serr) {
		ref, text, serr = tg.SendWith(tctx, fallback.alert, lvl, fallback.opts)
		interactive = fallback.interactive
	}
	tcancel()
	var recs []state.MessageRecord
	if serr != nil {
		log.Error("send failed", "channel", "telegram", "kind", string(kind), "err", serr)
	} else {
		recs = append(recs, messageRecord(a, ref))
	}

	req := state.PendingRequest{
		ID: id, SessionID: in.SessionID, Kind: string(kind), Tool: in.ToolName,
		InputHash: reply.InputHash(in.ToolInput), Created: now, Expires: now.Add(cfg.Replies.Timeout.D()),
		ChatID: ref.ChatID, MessageID: ref.MessageID, Text: text,
		AllowedUsers: cfg.AllowedTelegramUsers(), AuthChatID: chatID,
	}
	if kind == event.KindQuestion {
		if interactive {
			req.Options = len(primary.opts.Keyboard)
		}
	}
	waiting := serr == nil && interactive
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

	w := &reply.Waiter{
		ID: id, Text: text, Expires: req.Expires, ChatID: req.ChatID, MessageID: req.MessageID, Store: st, TG: tg, Log: log, Timing: replyTiming,
		LockPath: reply.LockPathIn(st.Path()),
		Disp:     &reply.Dispatcher{Store: st, TG: tg, ChatID: chatID, Allowed: cfg.AllowedTelegramUsers(), Log: log},
	}
	out := w.Wait(ctx)
	log.Debug("reply wait ended", "id", id, "resolved", out.Resolved)
	if out.Resolved != state.ResolvedPhone || out.Answer == nil {
		return nil
	}
	dec, err := reply.Decision(kind, in.ToolInput, out.Answer.Choice)
	if err != nil {
		log.Error("build decision", "id", id, "err", err)
		return nil
	}
	log.Info("decision emitted", "id", id, "choice", out.Answer.Choice)
	return dec
}

// replyPlan is one way to send a request to Telegram.
type replyPlan struct {
	alert       event.Alert
	opts        telegram.SendOptions
	interactive bool // whether a phone answer can come back
}

// Footers of messages that offer no approval.
const (
	footerNeedFull = `Set content_level = "full" for Telegram to approve from your phone`
	footerTooLong  = "Too long to review here — approve in the terminal"
	footerTerminal = "Answer in the terminal"
)

// maxButtonLabel is how many runes of an option label fit on its button.
const maxButtonLabel = 40

// telegramMessage prepares how a request is sent. primary is tried first;
// fallback is used when primary turns out not to fit one message untruncated.
//
// Permissions and plans offer Allow/Approve only at content level full and
// only when the whole command, plan or tool input is shown without cutting;
// otherwise the only button is the safe one (Deny / Keep planning). Questions
// get buttons only when exactly one single-select question can be shown whole
// and the buttons cannot be confused with each other.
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
			p := safe(footerNeedFull)
			return p, p
		}
		rv, ok := reply.Reviewable(in.ToolName, in.ToolInput)
		if !ok {
			return fallback, fallback
		}
		return replyPlan{a, telegram.SendOptions{
			Keyboard: [][]telegram.Button{{
				{Text: allow, Data: data(reply.ChoiceAllow)},
				{Text: deny, Data: data(reply.ChoiceDeny)},
			}},
			Review: &telegram.Review{Warnings: rv.Warnings, Description: rv.Description, Content: rv.Content, Notes: rv.Notes},
		}, true}, fallback
	}

	terminal := replyPlan{a, telegram.SendOptions{Footer: footerTerminal}, false}
	q, ok := reply.SingleQuestion(in.ToolInput)
	if !ok || lvl == channel.LevelMinimal {
		return terminal, terminal
	}
	text := channel.Sanitize(q.Text)
	if utf8.RuneCountInString(text) > channel.MessageLimit {
		return terminal, terminal
	}
	labels := make([]string, len(q.Options))
	btns := make([]string, len(q.Options))
	cut := make([]bool, len(q.Options))
	for i, l := range q.Options {
		labels[i] = channel.Sanitize(l)
		if labels[i] == "" {
			return terminal, terminal
		}
		btns[i] = channel.Truncate(labels[i], maxButtonLabel)
		cut[i] = utf8.RuneCountInString(labels[i]) > maxButtonLabel
	}
	for i := range btns {
		for j := range btns {
			if i != j && (cut[i] || cut[j]) && btns[i] == btns[j] {
				return terminal, terminal // buttons that look the same cannot be told apart
			}
		}
	}
	// The question itself is the message; the buttons are its options, which
	// are also listed in full in the body.
	qa := a
	qa.Message, qa.Preview = text, ""
	var kb [][]telegram.Button
	lines := []string{"", "Options:"}
	for i := range labels {
		kb = append(kb, []telegram.Button{{Text: btns[i], Data: data("o" + strconv.Itoa(i))}})
		lines = append(lines, strconv.Itoa(i+1)+". "+labels[i])
	}
	return replyPlan{qa, telegram.SendOptions{Keyboard: kb, Lines: lines, Strict: true}, true}, terminal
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
func runToolDone(cfg config.Config, log *logx.Logger, stdin io.Reader) {
	if !cfg.RepliesActive() {
		drainInput(stdin)
		return
	}
	in, err := readInput(stdin)
	if err != nil {
		log.Error("parse hook input", "kind", kindToolDone, "err", err)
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
