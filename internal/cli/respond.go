package cli

import (
	"context"
	"io"
	"os/signal"
	"strconv"
	"time"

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
		log.Debug("replies not active")
		return nil
	}
	st := state.OpenDefault()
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
	chatID, ok := cfg.ChatIDInt()
	if !ok {
		log.Error("replies need a numeric channels.telegram.chat_id")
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
		if len(others) > 0 {
			otherRes = sendAll(sctx, cfg, a, others, hc)
		}
	}()

	lvl, err := channel.ParseLevel(cfg.LevelFor("telegram"))
	if err != nil {
		lvl = channel.LevelMinimal
	}
	id := reply.NewID()
	ta, opts, interactive := telegramMessage(a, in, kind, lvl, id)
	tctx, tcancel := context.WithTimeout(sctx, cfg.General.HTTPTimeout.D())
	ref, text, serr := tg.SendWith(tctx, ta, lvl, opts)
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
	}
	if kind == event.KindQuestion {
		req.Options = len(opts.Keyboard)
	}
	waiting := serr == nil && interactive
	if waiting {
		if err := st.Update(func(s *state.State) error {
			s.Pending[id] = req
			return nil
		}); err != nil {
			log.Error("store pending request", "err", err)
			waiting = false
		}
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
		LockPath: reply.LockPathIn(state.Dir()),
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
	return dec
}

// telegramMessage prepares the Telegram alert, its keyboard and whether the
// request is answerable from the phone. Questions get buttons only when there
// is exactly one single-select question and the level discloses it.
func telegramMessage(a event.Alert, in event.HookInput, kind event.Kind, lvl channel.Level, id string) (event.Alert, telegram.SendOptions, bool) {
	btn := func(text, choice string) []telegram.Button {
		return []telegram.Button{{Text: text, Data: reply.CallbackData(id, choice)}}
	}
	switch kind {
	case event.KindPermission:
		return a, telegram.SendOptions{Keyboard: [][]telegram.Button{{
			{Text: "✅ Allow", Data: reply.CallbackData(id, reply.ChoiceAllow)},
			{Text: "❌ Deny", Data: reply.CallbackData(id, reply.ChoiceDeny)},
		}}}, true
	case event.KindPlan:
		return a, telegram.SendOptions{Keyboard: [][]telegram.Button{{
			{Text: "✅ Approve", Data: reply.CallbackData(id, reply.ChoiceAllow)},
			{Text: "✏️ Keep planning", Data: reply.CallbackData(id, reply.ChoiceDeny)},
		}}}, true
	}
	q, ok := reply.SingleQuestion(in.ToolInput)
	if !ok || lvl == channel.LevelMinimal {
		return a, telegram.SendOptions{Footer: "Answer in the terminal"}, false
	}
	// The question itself is the message; the buttons are its options.
	a.Message, a.Preview = q.Text, ""
	var kb [][]telegram.Button
	for i, label := range q.Options {
		kb = append(kb, btn(channel.Truncate(label, 40), "o"+strconv.Itoa(i)))
	}
	return a, telegram.SendOptions{Keyboard: kb}, true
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
	err := state.OpenDefault().Update(func(s *state.State) error {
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
		return
	}
	in, err := readInput(stdin)
	if err != nil {
		log.Error("parse hook input", "kind", kindToolDone, "err", err)
		return
	}
	var id string
	var found bool
	err = state.OpenDefault().Update(func(s *state.State) error {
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
