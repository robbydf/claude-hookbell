package reply

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/robbydf/claude-hookbell/internal/channel"
	"github.com/robbydf/claude-hookbell/internal/channel/slack"
	"github.com/robbydf/claude-hookbell/internal/channel/slack/slacktest"
	"github.com/robbydf/claude-hookbell/internal/channel/telegram"
	"github.com/robbydf/claude-hookbell/internal/reply/qflow"
	"github.com/robbydf/claude-hookbell/internal/state"
)

const (
	slChan = "C1"
	slUser = "U1"
)

var slackBlocks = json.RawMessage(`[{"type":"section","text":{"type":"mrkdwn","text":"orig-secret-content"}},` +
	`{"type":"actions","block_id":"hb","elements":[{"type":"button","text":{"type":"plain_text","text":"Allow"},"action_id":"hb:abcdef:a","value":"hb:abcdef:a"}]}]`)

type senv struct {
	*env
	sl   *slacktest.Server
	api  *slack.API
	disp *SlackDispatcher
}

func newSEnv(t *testing.T) *senv {
	t.Helper()
	e := newEnv(t)
	sl := slacktest.New(t)
	api := slack.NewAPI(slacktest.BotToken, slack.WithBaseURL(sl.URL()))
	return &senv{env: e, sl: sl, api: api,
		disp: &SlackDispatcher{Store: e.store, API: api, Channel: slChan, Allowed: []string{slUser}, Log: e.log}}
}

// addSlack stores a request that was sent to Slack (message ts) and, when tg
// is not 0, to Telegram (message id).
func (s *senv) addSlack(t *testing.T, id, kind, ts string, tg int64, ttl time.Duration) state.PendingRequest {
	t.Helper()
	r := state.PendingRequest{ID: id, SessionID: "sess-" + id, Kind: kind, Tool: "Bash", InputHash: "h",
		Created: time.Now(), Expires: time.Now().Add(ttl),
		Slack: &state.SlackMessage{Channel: slChan, TS: ts, Blocks: slackBlocks, Fallback: "fb " + id,
			AuthChannel: slChan, AllowedUsers: []string{slUser}}}
	if tg != 0 {
		r.ChatID, r.MessageID, r.Text = "42", itoa(tg), "<b>orig "+id+"</b>"
		r.AllowedUsers, r.AuthChatID = []int64{testUser}, testChat
	}
	if err := s.store.Update(func(st *state.State) error { st.Pending[id] = r; return nil }); err != nil {
		t.Fatal(err)
	}
	return r
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func (s *senv) socket() *slack.Socket {
	return &slack.Socket{API: slack.NewAPI(slacktest.AppToken, slack.WithBaseURL(s.sl.URL()), slack.WithLoopbackSocket()), Log: s.log}
}

func (s *senv) slackChan(r state.PendingRequest) *SlackChannel {
	return &SlackChannel{Sock: s.socket(), Disp: s.disp, Log: s.log, Channel: r.Slack.Channel, TS: r.Slack.TS,
		Fallback: r.Slack.Fallback, Blocks: slackBlocks}
}

func (s *senv) waiter(id string, r state.PendingRequest, chans ...Channel) *Waiter {
	return &Waiter{ID: id, Expires: r.Expires, Store: s.store, Channels: chans, LockDir: s.dir, Log: s.log, Timing: slackFast}
}

var slackFast = Timing{Tick: 10 * time.Millisecond, PollTimeout: 1, PollGap: 5 * time.Millisecond,
	ErrBackoff: 10 * time.Millisecond, ConflictBackoff: 10 * time.Millisecond, SocketBackoff: 10 * time.Millisecond}

func (s *senv) ephemerals() []string {
	var out []string
	for _, c := range s.sl.Calls("chat.postEphemeral") {
		out = append(out, c.Body["user"].(string)+": "+c.Body["text"].(string))
	}
	return out
}

func (s *senv) updateText(i int) string {
	c := s.sl.Calls("chat.update")
	if i >= len(c) {
		return ""
	}
	b, _ := json.Marshal(c[i].Body)
	return string(b)
}

func tapOf(user, ch, ts, id string) slack.Tap {
	return slack.Tap{UserID: user, ChannelID: ch, MessageTS: ts, ActionID: id, Value: id}
}

func TestSlackDispatchValidation(t *testing.T) {
	question := func(r *state.PendingRequest) { r.Kind, r.Options = "question", 2 }
	tests := []struct {
		name     string
		tap      slack.Tap
		prep     func(*state.PendingRequest)
		notice   string // "" = no notice (accepted)
		accepted bool
	}{
		{name: "allow", tap: tapOf(slUser, slChan, "1.1", "hb:abcdef:a"), accepted: true},
		{name: "deny", tap: tapOf(slUser, slChan, "1.1", "hb:abcdef:d"), accepted: true},
		{name: "wrong user", tap: tapOf("U9", slChan, "1.1", "hb:abcdef:a"), notice: noticeDenied},
		{name: "wrong channel", tap: tapOf(slUser, "C2", "1.1", "hb:abcdef:a"), notice: noticeDenied},
		{name: "no message timestamp", tap: tapOf(slUser, slChan, "", "hb:abcdef:a"), notice: noticeDenied},
		{name: "no user", tap: tapOf("", slChan, "1.1", "hb:abcdef:a"), notice: ""},
		{name: "wrong message ts", tap: tapOf(slUser, slChan, "9.9", "hb:abcdef:a"), notice: noticeExpired},
		{name: "unknown id", tap: tapOf(slUser, slChan, "1.1", "hb:zzzzzz:a"), notice: noticeExpired},
		{name: "garbage action", tap: tapOf(slUser, slChan, "1.1", "nonsense"), notice: noticeExpired},
		{name: "value differs from action id", tap: slack.Tap{UserID: slUser, ChannelID: slChan, MessageTS: "1.1",
			ActionID: "hb:abcdef:d", Value: "hb:abcdef:a"}, notice: noticeExpired},
		{name: "bad choice for kind", tap: tapOf(slUser, slChan, "1.1", "hb:abcdef:o1"), notice: noticeExpired},
		{name: "option out of range", tap: tapOf(slUser, slChan, "1.1", "hb:abcdef:o2"), prep: question, notice: noticeDenied},
		{name: "option in range", tap: tapOf(slUser, slChan, "1.1", "hb:abcdef:o1"), prep: question, accepted: true},
		{name: "resolved in terminal", tap: tapOf(slUser, slChan, "1.1", "hb:abcdef:a"), notice: noticeExpired,
			prep: func(r *state.PendingRequest) { r.Resolved = state.ResolvedTerminal }},
		{name: "expired", tap: tapOf(slUser, slChan, "1.1", "hb:abcdef:a"), notice: noticeExpired,
			prep: func(r *state.PendingRequest) { r.Expires = time.Now().Add(-time.Second) }},
		{name: "already answered", tap: tapOf(slUser, slChan, "1.1", "hb:abcdef:d"), notice: noticeAnswered,
			prep: func(r *state.PendingRequest) { r.Answer = &state.Answer{Choice: "a", ByID: slUser, Channel: "slack"} }},
		{name: "request lacks this user", tap: tapOf(slUser, slChan, "1.1", "hb:abcdef:a"), notice: noticeDenied,
			prep: func(r *state.PendingRequest) { r.Slack.AllowedUsers = []string{"U7"} }},
		{name: "request has no allowed users", tap: tapOf(slUser, slChan, "1.1", "hb:abcdef:a"), notice: noticeDenied,
			prep: func(r *state.PendingRequest) { r.Slack.AllowedUsers = nil }},
		{name: "request authorized another channel", tap: tapOf(slUser, slChan, "1.1", "hb:abcdef:a"), notice: noticeDenied,
			prep: func(r *state.PendingRequest) { r.Slack.AuthChannel = "C2" }},
		{name: "request stored another channel", tap: tapOf(slUser, slChan, "1.1", "hb:abcdef:a"), notice: noticeExpired,
			prep: func(r *state.PendingRequest) { r.Slack.Channel = "C2" }},
		{name: "request has no slack message", tap: tapOf(slUser, slChan, "1.1", "hb:abcdef:a"), notice: noticeExpired,
			prep: func(r *state.PendingRequest) { r.Slack = nil }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := newSEnv(t)
			s.addSlack(t, "abcdef", "permission", "1.1", 0, time.Hour)
			if tc.prep != nil {
				err := s.store.Update(func(st *state.State) error {
					r := st.Pending["abcdef"]
					tc.prep(&r)
					st.Pending["abcdef"] = r
					return nil
				})
				if err != nil {
					t.Fatal(err)
				}
			}
			before := s.pending(t, "abcdef")
			got := s.disp.Handle(context.Background(), tc.tap)
			if got != tc.accepted {
				t.Errorf("accepted = %v", got)
			}
			eph := s.ephemerals()
			if tc.accepted || tc.notice == "" {
				if len(eph) != 0 {
					t.Errorf("ephemerals: %v", eph)
				}
			} else if len(eph) != 1 || !strings.HasSuffix(eph[0], ": "+tc.notice) {
				t.Errorf("ephemerals = %v, want notice %q", eph, tc.notice)
			}
			after := s.pending(t, "abcdef")
			if tc.accepted {
				_, choice, _ := ParseCallbackData(tc.tap.ActionID)
				a := after.Answer
				if a == nil || a.Choice != choice || a.ByID != slUser || a.Via() != "slack" || a.By != 0 {
					t.Errorf("answer: %+v", a)
				}
				if after.HasText() {
					t.Errorf("message body kept: %+v", after.Slack)
				}
				up := s.updateText(0)
				if !strings.Contains(up, "orig-secret-content") || !strings.Contains(up, "from phone") || strings.Contains(up, "hb:abcdef") {
					t.Errorf("edit: %s", up)
				}
				log := s.logText()
				if !strings.Contains(log, `"msg":"reply"`) || !strings.Contains(log, `"choice":"`+choice+`"`) || !strings.Contains(log, `"channel":"slack"`) {
					t.Errorf("audit line missing:\n%s", log)
				}
				if strings.Contains(log, "orig-secret-content") {
					t.Error("message content leaked into the log")
				}
			} else {
				if (after.Answer == nil) != (before.Answer == nil) {
					t.Errorf("answer changed: %+v", after.Answer)
				}
				if s.sl.Count("chat.update") != 0 {
					t.Error("message edited for a refused tap")
				}
			}
		})
	}
}

func TestSlackDoubleTapSingleUse(t *testing.T) {
	s := newSEnv(t)
	s.addSlack(t, "abcdef", "permission", "1.1", 0, time.Hour)
	if !s.disp.Handle(context.Background(), tapOf(slUser, slChan, "1.1", "hb:abcdef:a")) {
		t.Fatal("first tap refused")
	}
	if s.disp.Handle(context.Background(), tapOf(slUser, slChan, "1.1", "hb:abcdef:d")) {
		t.Fatal("second tap accepted")
	}
	if got := s.pending(t, "abcdef").Answer.Choice; got != "a" {
		t.Errorf("answer = %s", got)
	}
	if eph := s.ephemerals(); len(eph) != 1 || !strings.HasSuffix(eph[0], noticeAnswered) {
		t.Errorf("ephemerals: %v", eph)
	}
	if s.sl.Count("chat.update") != 1 {
		t.Errorf("edits: %d", s.sl.Count("chat.update"))
	}
}

func TestSlackConcurrentTapsOnlyOneWins(t *testing.T) {
	s := newSEnv(t)
	s.addSlack(t, "abcdef", "permission", "1.1", 0, time.Hour)
	var wg sync.WaitGroup
	var mu sync.Mutex
	won := 0
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if s.disp.Handle(context.Background(), tapOf(slUser, slChan, "1.1", "hb:abcdef:"+map[bool]string{true: "a", false: "d"}[i%2 == 0])) {
				mu.Lock()
				won++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if won != 1 || s.sl.Count("chat.update") != 1 {
		t.Errorf("won %d, edits %d", won, s.sl.Count("chat.update"))
	}
}

func TestSlackWaitPhoneAnswer(t *testing.T) {
	s := newSEnv(t)
	r := s.addSlack(t, "abcdef", "permission", "1.1", 0, time.Hour)
	s.sl.Tap(slacktest.Tap{User: slUser, Channel: slChan, TS: "1.1", ActionID: "hb:abcdef:a"})
	out := s.waiter("abcdef", r, s.slackChan(r)).Wait(context.Background())
	if out.Resolved != state.ResolvedPhone || out.Answer == nil || out.Answer.Choice != "a" || out.Answer.Via() != "slack" {
		t.Fatalf("outcome: %+v", out)
	}
	if got := s.pending(t, "abcdef"); got.Resolved != state.ResolvedPhone || got.HasText() {
		t.Errorf("state: %+v", got)
	}
	if n := s.sl.Count("chat.update"); n != 1 {
		t.Errorf("edits = %d, want 1 (dispatcher only)", n)
	}
	if acks := s.sl.Acks(); len(acks) != 1 {
		t.Errorf("acks: %v", acks)
	}
}

func TestCrossChannelSlackAnswersTelegramMessageClosed(t *testing.T) {
	s := newSEnv(t)
	r := s.addSlack(t, "abcdef", "permission", "1.1", 7, time.Hour)
	s.sl.Tap(slacktest.Tap{User: slUser, Channel: slChan, TS: "1.1", ActionID: "hb:abcdef:a"})
	tgc := &TelegramChannel{Store: s.store, TG: s.f.notifier(), Disp: s.env.disp, Log: s.log, ChatID: r.ChatID, MessageID: r.MessageID, Text: r.Text}
	out := s.waiter("abcdef", r, tgc, s.slackChan(r)).Wait(context.Background())
	if out.Resolved != state.ResolvedPhone || out.Answer.Via() != "slack" {
		t.Fatalf("outcome: %+v", out)
	}
	ed := s.f.last("editMessageText")
	if ed == nil || !strings.Contains(ed["text"].(string), "<b>orig abcdef</b>") || !strings.Contains(ed["text"].(string), "Answered on Slack") {
		t.Errorf("telegram edit: %v", ed)
	}
	if kb, ok := ed["reply_markup"].(map[string]any); !ok || len(kb["inline_keyboard"].([]any)) != 0 {
		t.Errorf("telegram keyboard not removed: %v", ed["reply_markup"])
	}
	if s.f.count("editMessageText") != 1 || s.sl.Count("chat.update") != 1 {
		t.Errorf("edits: telegram %d slack %d, want one each", s.f.count("editMessageText"), s.sl.Count("chat.update"))
	}
	if up := s.updateText(0); !strings.Contains(up, "from phone") || strings.Contains(up, "Answered on") {
		t.Errorf("slack edit: %s", up)
	}
}

func TestCrossChannelTelegramAnswersSlackMessageClosed(t *testing.T) {
	s := newSEnv(t)
	r := s.addSlack(t, "abcdef", "permission", "1.1", 7, time.Hour)
	s.f.tap(testUser, testChat, 7, "hb:abcdef:d")
	tgc := &TelegramChannel{Store: s.store, TG: s.f.notifier(), Disp: s.env.disp, Log: s.log, ChatID: r.ChatID, MessageID: r.MessageID, Text: r.Text}
	out := s.waiter("abcdef", r, tgc, s.slackChan(r)).Wait(context.Background())
	if out.Resolved != state.ResolvedPhone || out.Answer.Via() != "telegram" || out.Answer.Choice != "d" {
		t.Fatalf("outcome: %+v", out)
	}
	up := s.updateText(0)
	if !strings.Contains(up, "Answered on Telegram") || !strings.Contains(up, "orig-secret-content") || strings.Contains(up, "hb:abcdef") {
		t.Errorf("slack edit: %s", up)
	}
	ed := s.f.last("editMessageText")
	if ed == nil || !strings.Contains(ed["text"].(string), "from phone") || strings.Contains(ed["text"].(string), "Answered on") {
		t.Errorf("telegram edit: %v", ed)
	}
	if s.f.count("editMessageText") != 1 || s.sl.Count("chat.update") != 1 {
		t.Errorf("edits: telegram %d slack %d", s.f.count("editMessageText"), s.sl.Count("chat.update"))
	}
}

func TestCrossChannelFirstAnswerWins(t *testing.T) {
	s := newSEnv(t)
	r := s.addSlack(t, "abcdef", "permission", "1.1", 7, time.Hour)
	// Both taps are queued; whichever the leaders process first wins and the
	// other is refused as already answered.
	s.f.tap(testUser, testChat, 7, "hb:abcdef:d")
	s.sl.Tap(slacktest.Tap{User: slUser, Channel: slChan, TS: "1.1", ActionID: "hb:abcdef:a"})
	tgc := &TelegramChannel{Store: s.store, TG: s.f.notifier(), Disp: s.env.disp, Log: s.log, ChatID: r.ChatID, MessageID: r.MessageID, Text: r.Text}
	w := s.waiter("abcdef", r, tgc, s.slackChan(r))
	out := w.Wait(context.Background())
	if out.Resolved != state.ResolvedPhone || out.Answer == nil {
		t.Fatalf("outcome: %+v", out)
	}
	got := s.pending(t, "abcdef").Answer
	if got.Choice != out.Answer.Choice || got.Via() != out.Answer.Via() {
		t.Errorf("state %+v vs outcome %+v", got, out.Answer)
	}
	// Whatever won, the loser's message was closed with "Answered on <winner>".
	winner := map[string]string{"telegram": "Telegram", "slack": "Slack"}[out.Answer.Via()]
	var loser string
	if out.Answer.Via() == "slack" {
		loser = marshalOf(s.f.last("editMessageText"))
	} else {
		loser = s.updateText(0)
	}
	if !strings.Contains(loser, "Answered on "+winner) {
		t.Errorf("loser edit lacks the winner: %s", loser)
	}
}

func marshalOf(v any) string { b, _ := json.Marshal(v); return string(b) }

func TestCrossChannelTerminalAndExpiryCloseBoth(t *testing.T) {
	for _, tc := range []struct {
		name string
		line string
		run  func(s *senv, w *Waiter) Outcome
	}{
		{"terminal", LineTerminal, func(s *senv, w *Waiter) Outcome {
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan Outcome, 1)
			go func() { done <- w.Wait(ctx) }()
			time.Sleep(60 * time.Millisecond)
			cancel()
			return <-done
		}},
		{"expired", LineExpired, func(s *senv, w *Waiter) Outcome { return w.Wait(context.Background()) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newSEnv(t)
			ttl := time.Hour
			if tc.name == "expired" {
				ttl = 150 * time.Millisecond
			}
			r := s.addSlack(t, "abcdef", "permission", "1.1", 7, ttl)
			tgc := &TelegramChannel{Store: s.store, TG: s.f.notifier(), Disp: s.env.disp, Log: s.log, ChatID: r.ChatID, MessageID: r.MessageID, Text: r.Text}
			out := tc.run(s, s.waiter("abcdef", r, tgc, s.slackChan(r)))
			if out.Resolved == state.ResolvedPhone {
				t.Fatalf("outcome %+v", out)
			}
			ed := s.f.last("editMessageText")
			if ed == nil || !strings.Contains(ed["text"].(string), tc.line) {
				t.Errorf("telegram edit: %v", ed)
			}
			if up := s.updateText(0); !strings.Contains(up, strings.TrimPrefix(tc.line, "↩️ ")) || strings.Contains(up, "hb:abcdef") {
				t.Errorf("slack edit: %s", up)
			}
			if s.f.count("editMessageText") != 1 || s.sl.Count("chat.update") != 1 {
				t.Errorf("edits: telegram %d slack %d", s.f.count("editMessageText"), s.sl.Count("chat.update"))
			}
		})
	}
}

func TestSlackClosingEditWhenRequestVanishes(t *testing.T) {
	s := newSEnv(t)
	r := s.addSlack(t, "abcdef", "permission", "1.1", 0, time.Hour)
	done := make(chan Outcome, 1)
	w := s.waiter("abcdef", r, s.slackChan(r))
	go func() { done <- w.Wait(context.Background()) }()
	time.Sleep(60 * time.Millisecond)
	if err := s.store.Update(func(st *state.State) error { delete(st.Pending, "abcdef"); return nil }); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Wait ignored the vanished request")
	}
	c := s.sl.Calls("chat.update")
	if len(c) != 1 || c[0].Body["ts"] != "1.1" || !strings.Contains(s.updateText(0), "orig-secret-content") {
		t.Errorf("updates: %+v", c)
	}
}

func TestSlackWaitIgnoresAnswerFromUserNotAllowedByRequest(t *testing.T) {
	s := newSEnv(t)
	r := s.addSlack(t, "abcdef", "permission", "1.1", 0, time.Hour)
	// Written by hand: not by the dispatcher.
	err := s.store.Update(func(st *state.State) error {
		p := st.Pending["abcdef"]
		p.Answer = &state.Answer{Choice: "a", ByID: "U666", Channel: "slack", At: time.Now()}
		st.Pending["abcdef"] = p
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	out := s.waiter("abcdef", r, s.slackChan(r)).Wait(context.Background())
	if out.Resolved == state.ResolvedPhone || out.Answer != nil {
		t.Fatalf("forged answer accepted: %+v", out)
	}
	if !strings.Contains(s.logText(), "ignoring answer from a user the request does not allow") {
		t.Errorf("not logged:\n%s", s.logText())
	}
	// A Telegram-shaped answer on a request without Telegram authorization is no better.
	r2 := s.addSlack(t, "ghijkl", "permission", "1.2", 0, time.Hour)
	_ = s.store.Update(func(st *state.State) error {
		p := st.Pending["ghijkl"]
		p.Answer = &state.Answer{Choice: "a", By: testUser, At: time.Now()}
		st.Pending["ghijkl"] = p
		return nil
	})
	if out := s.waiter("ghijkl", r2, s.slackChan(r2)).Wait(context.Background()); out.Resolved == state.ResolvedPhone {
		t.Fatalf("cross-channel forged answer accepted: %+v", out)
	}
}

func TestSlackLeaderDispatchesForOtherRequests(t *testing.T) {
	s := newSEnv(t)
	ra := s.addSlack(t, "aaaaaa", "permission", "1.1", 0, time.Hour)
	rb := s.addSlack(t, "bbbbbb", "permission", "1.2", 0, time.Hour)
	outA, outB := make(chan Outcome, 1), make(chan Outcome, 1)
	ctxA, cancelA := context.WithCancel(context.Background())
	go func() { outA <- s.waiter("aaaaaa", ra, s.slackChan(ra)).Wait(ctxA) }()
	waitUntil(t, "a connection", s.sl.Connected)
	go func() { outB <- s.waiter("bbbbbb", rb, s.slackChan(rb)).Wait(context.Background()) }()
	time.Sleep(100 * time.Millisecond)
	if n := s.sl.Connections(); n != 1 {
		t.Fatalf("%d sockets open with two waiters; only the leader may hold one", n)
	}
	// The tap for B arrives on A's socket and is dispatched by A's process.
	s.sl.Tap(slacktest.Tap{User: slUser, Channel: slChan, TS: "1.2", ActionID: "hb:bbbbbb:d"})
	select {
	case o := <-outB:
		if o.Resolved != state.ResolvedPhone || o.Answer.Choice != "d" {
			t.Fatalf("B: %+v", o)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("B was not answered through the leader")
	}
	cancelA()
	if o := <-outA; o.Resolved != state.ResolvedTerminal {
		t.Errorf("A: %+v", o)
	}
}

func TestSlackLeadershipHandover(t *testing.T) {
	s := newSEnv(t)
	ra := s.addSlack(t, "aaaaaa", "permission", "1.1", 0, time.Hour)
	rb := s.addSlack(t, "bbbbbb", "permission", "1.2", 0, time.Hour)
	ctxA, cancelA := context.WithCancel(context.Background())
	outA, outB := make(chan Outcome, 1), make(chan Outcome, 1)
	go func() { outA <- s.waiter("aaaaaa", ra, s.slackChan(ra)).Wait(ctxA) }()
	waitUntil(t, "A's connection", s.sl.Connected)
	go func() { outB <- s.waiter("bbbbbb", rb, s.slackChan(rb)).Wait(context.Background()) }()
	time.Sleep(60 * time.Millisecond)
	cancelA()
	<-outA
	// B takes over the socket and can still be answered.
	waitUntil(t, "B's connection", func() bool { return s.sl.Connections() == 2 && s.sl.Connected() })
	s.sl.Tap(slacktest.Tap{User: slUser, Channel: slChan, TS: "1.2", ActionID: "hb:bbbbbb:a"})
	select {
	case o := <-outB:
		if o.Resolved != state.ResolvedPhone {
			t.Fatalf("B: %+v", o)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no handover")
	}
}

func TestSlackAndTelegramLeadershipAreIndependent(t *testing.T) {
	// One waiter leads both channels: the two locks are separate files.
	s := newSEnv(t)
	r := s.addSlack(t, "abcdef", "permission", "1.1", 7, time.Hour)
	tgc := &TelegramChannel{Store: s.store, TG: s.f.notifier(), Disp: s.env.disp, Log: s.log, ChatID: r.ChatID, MessageID: r.MessageID, Text: r.Text}
	done := make(chan Outcome, 1)
	ctx, cancel := context.WithCancel(context.Background())
	go func() { done <- s.waiter("abcdef", r, tgc, s.slackChan(r)).Wait(ctx) }()
	waitUntil(t, "slack socket", s.sl.Connected)
	waitUntil(t, "telegram polling", func() bool { return s.f.count("getUpdates") > 0 })
	cancel()
	<-done
	if SlackLockName == PollerLockName {
		t.Fatal("lock names collide")
	}
}

func TestSlackReconnectDuringWait(t *testing.T) {
	s := newSEnv(t)
	r := s.addSlack(t, "abcdef", "permission", "1.1", 0, time.Hour)
	done := make(chan Outcome, 1)
	go func() { done <- s.waiter("abcdef", r, s.slackChan(r)).Wait(context.Background()) }()
	waitUntil(t, "connection", s.sl.Connected)
	s.sl.Disconnect("refresh_requested")
	waitUntil(t, "reconnect", func() bool { return s.sl.Connections() == 2 && s.sl.Connected() })
	s.sl.Tap(slacktest.Tap{User: slUser, Channel: slChan, TS: "1.1", ActionID: "hb:abcdef:a"})
	select {
	case o := <-done:
		if o.Resolved != state.ResolvedPhone {
			t.Fatalf("%+v", o)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("tap after reconnect was lost")
	}
}

func TestSlackPanicInDispatcherDoesNotEscape(t *testing.T) {
	s := newSEnv(t)
	r := s.addSlack(t, "abcdef", "permission", "1.1", 0, 500*time.Millisecond)
	s.sl.Tap(slacktest.Tap{User: slUser, Channel: slChan, TS: "1.1", ActionID: "hb:abcdef:a"})
	ch := s.slackChan(r)
	ch.Disp = &SlackDispatcher{Store: nil, API: s.api, Channel: slChan, Allowed: []string{slUser}, Log: s.log} // nil store panics
	out := s.waiter("abcdef", r, ch).Wait(context.Background())
	if out.Resolved != state.ResolvedExpired {
		t.Fatalf("outcome: %+v", out)
	}
	if !strings.Contains(s.logText(), "panic handling a tap") {
		t.Errorf("panic not logged:\n%s", s.logText())
	}
}

func TestAnswerAllowed(t *testing.T) {
	tg := state.PendingRequest{AllowedUsers: []int64{5}, Slack: &state.SlackMessage{AllowedUsers: []string{"U5"}}}
	for _, tc := range []struct {
		name string
		a    *state.Answer
		want bool
	}{
		{"none", nil, false},
		{"telegram ok", &state.Answer{By: 5}, true},
		{"telegram ok explicit", &state.Answer{By: 5, Channel: "telegram"}, true},
		{"telegram wrong", &state.Answer{By: 6}, false},
		{"slack ok", &state.Answer{ByID: "U5", Channel: "slack"}, true},
		{"slack wrong", &state.Answer{ByID: "U6", Channel: "slack"}, false},
		{"slack empty id", &state.Answer{Channel: "slack"}, false},
		{"unknown channel", &state.Answer{By: 5, ByID: "U5", Channel: "sms"}, false},
	} {
		r := tg
		r.Answer = tc.a
		if got := r.AnswerAllowed(); got != tc.want {
			t.Errorf("%s: %v", tc.name, got)
		}
	}
	noSlack := state.PendingRequest{Answer: &state.Answer{ByID: "U5", Channel: "slack"}}
	if noSlack.AnswerAllowed() {
		t.Error("slack answer accepted on a request without a slack message")
	}
}

func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestSlackRefusalNoticesAreRateLimitedPerUser(t *testing.T) {
	s := newSEnv(t)
	s.addSlack(t, "abcdef", "permission", "1.1", 0, time.Minute)
	now := time.Now()
	s.disp.Now = func() time.Time { return now }
	bad := tapOf("U9", slChan, "1.1", "hb:abcdef:a")
	for i := 0; i < 5; i++ {
		s.disp.Handle(context.Background(), bad)
	}
	if n := len(s.ephemerals()); n != 1 {
		t.Fatalf("%d notices for one user in 10s, want 1", n)
	}
	other := tapOf("U8", slChan, "1.1", "hb:abcdef:a")
	s.disp.Handle(context.Background(), other)
	if n := len(s.ephemerals()); n != 2 {
		t.Errorf("another user got no notice: %d", n)
	}
	now = now.Add(11 * time.Second)
	s.disp.Handle(context.Background(), bad)
	if n := len(s.ephemerals()); n != 3 {
		t.Errorf("no notice after the interval: %d", n)
	}
}

func TestSlackRedeliveredTapGetsNoNotice(t *testing.T) {
	s := newSEnv(t)
	r := s.addSlack(t, "abcdef", "permission", "1.1", 0, time.Minute)
	if !s.disp.Handle(context.Background(), tapOf(slUser, slChan, "1.1", "hb:abcdef:d")) {
		t.Fatal("first tap refused")
	}
	redo := tapOf(slUser, slChan, "1.1", "hb:abcdef:a")
	redo.Retry = true
	if s.disp.Handle(context.Background(), redo) {
		t.Error("redelivered tap accepted again")
	}
	redo.UserID = "U9"
	s.disp.Handle(context.Background(), redo)
	if eph := s.ephemerals(); len(eph) != 0 {
		t.Errorf("notices for a redelivery: %v", eph)
	}
	if got := s.pending(t, r.ID).Answer; got == nil || got.Choice != "d" {
		t.Errorf("answer: %+v", got)
	}
}

func TestStopPollSharesOneDeadline(t *testing.T) {
	// Receivers that never end: stopping them all takes stopWait in total,
	// not stopWait per receiver.
	var ps []*poller
	for i := 0; i < 3; i++ {
		p := &poller{}
		p.start(context.Background(), func(ctx context.Context) { select {} })
		ps = append(ps, p)
	}
	start := time.Now()
	for _, p := range ps {
		p.cancel()
	}
	stopAll(ps, 300*time.Millisecond)
	if d := time.Since(start); d > 450*time.Millisecond {
		t.Errorf("took %v for three stuck receivers, want about 300ms", d)
	}
}

// --- question flows on both channels ---

func (s *senv) flowSlackChan(id string) *SlackChannel {
	return &SlackChannel{Sock: s.socket(), Disp: s.disp, Log: s.log, Bot: slack.NewBot(slacktest.BotToken, slChan, slack.WithBaseURL(s.sl.URL())),
		ReqID: id, Level: channel.LevelFull}
}

// slackPostsOf counts the chat.postMessage calls whose blocks mention text.
func (s *senv) slackPostsOf(text string) int {
	n := 0
	for _, c := range s.sl.Calls("chat.postMessage") {
		if strings.Contains(marshalOf(c.Body), text) {
			n++
		}
	}
	return n
}

func TestFlowMirrorsBothChannels(t *testing.T) {
	s := newSEnv(t)
	tgc, slc := s.flowChan("abcdef"), s.flowSlackChan("abcdef")
	r := addFlow(t, s.store, "abcdef", twoQ(), time.Hour, tgc, slc)
	tg0 := postedOf(t, s.store, "abcdef", 0, "telegram")
	sl0 := postedOf(t, s.store, "abcdef", 0, "slack")
	if !strings.Contains(marshalOf(sl0.Blocks), "hb:abcdef:0o1") || strings.Contains(marshalOf(sl0.Blocks), "hb:abcdef:0x") {
		t.Errorf("slack step 0 blocks: %s", sl0.Blocks)
	}
	// Both taps arrive before advance runs: exactly one wins.
	if !s.disp.Handle(context.Background(), tapOf(slUser, slChan, sl0.MessageID, "hb:abcdef:0o1")) {
		t.Fatal("slack tap refused")
	}
	if s.env.disp.Handle(context.Background(), telegram.Callback{ID: "x", FromID: testUser, ChatID: testChat,
		MessageID: msgID(t, tg0), HasMessage: true, Data: "hb:abcdef:0o0"}) {
		t.Fatal("late telegram tap accepted")
	}
	if ts := s.f.toasts(); len(ts) != 1 || ts[0] != toastAnswered {
		t.Errorf("toasts: %v", ts)
	}
	if up := s.updateText(0); !strings.Contains(up, "✅ B") || strings.Contains(up, "hb:abcdef") {
		t.Errorf("slack edit: %s", up)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := runWait(flowWaiter(s.store, s.dir, s.log, r, tgc, slc), ctx)
	eventually(t, "question 2 on both", func() bool {
		return s.f.count("sendMessage") == 2 && s.sl.Count("chat.postMessage") == 2
	})
	eventually(t, "telegram copy closed", func() bool { return len(s.f.editsOf(msgID(t, tg0))) == 1 })
	if ed := s.f.editsOf(msgID(t, tg0)); !strings.Contains(ed[0], "↩️ Answered on Slack") || !strings.Contains(ed[0], "First question?") {
		t.Errorf("telegram Q1 edit: %v", ed)
	}
	if s.slackPostsOf("Question 2/2") != 1 || !strings.Contains(s.f.sentTexts()[1], "Question 2/2") {
		t.Error("question 2 not posted to both")
	}
	p := s.pending(t, "abcdef")
	if len(p.Flow.Answers) != 1 || p.Flow.Answers[0] != "B" || p.Flow.AnsweredVia[0] != "slack" {
		t.Errorf("flow: %+v", p.Flow)
	}
	for _, m := range p.Flow.Posted {
		if m.Step == 0 && !m.Closed {
			t.Errorf("step 0 copy on %s not closed", m.Channel)
		}
	}
	cancel()
	out := <-done
	if out.Resolved != state.ResolvedTerminal {
		t.Errorf("outcome: %+v", out)
	}
	// The open Q2 copies were closed; Q1's were not touched again.
	if ed := s.f.editsOf(msgID(t, tg0)); len(ed) != 1 {
		t.Errorf("telegram Q1 edits: %v", ed)
	}
	if n := s.sl.Count("chat.update"); n != 2 || !strings.Contains(s.updateText(1), LineTerminal) {
		t.Errorf("slack updates %d: %s", n, s.updateText(1))
	}
}

func TestFlowCompletedOnSlackClosesTelegramCopy(t *testing.T) {
	s := newSEnv(t)
	f := twoQ()
	f.Questions = f.Questions[:1]
	tgc, slc := s.flowChan("abcdef"), s.flowSlackChan("abcdef")
	r := addFlow(t, s.store, "abcdef", f, time.Hour, tgc, slc)
	tg0 := postedOf(t, s.store, "abcdef", 0, "telegram")
	sl0 := postedOf(t, s.store, "abcdef", 0, "slack")
	s.sl.Tap(slacktest.Tap{User: slUser, Channel: slChan, TS: sl0.MessageID, ActionID: "hb:abcdef:0o2"})
	out := flowWaiter(s.store, s.dir, s.log, r, tgc, slc).Wait(context.Background())
	if out.Resolved != state.ResolvedPhone || out.Answer == nil || out.Answer.Via() != "slack" || out.Answer.ByID != slUser ||
		out.Answer.Choice != ChoiceComplete || out.Flow == nil || out.Flow.Answers[0] != "C" {
		t.Fatalf("outcome: %+v", out)
	}
	if ed := s.f.editsOf(msgID(t, tg0)); len(ed) != 1 || !strings.Contains(ed[0], "Answered on Slack") {
		t.Errorf("telegram edits: %v", ed)
	}
	if n := s.sl.Count("chat.update"); n != 1 {
		t.Errorf("slack updates: %d", n)
	}
}

func TestFlowAdvancePostFailure(t *testing.T) {
	t.Run("one failure is retried", func(t *testing.T) {
		s := newSEnv(t)
		tgc, slc := s.flowChan("abcdef"), s.flowSlackChan("abcdef")
		r := addFlow(t, s.store, "abcdef", twoQ(), time.Hour, tgc, slc)
		tg0 := postedOf(t, s.store, "abcdef", 0, "telegram")
		s.sl.APIErrorSeq["chat.postMessage"] = []string{"internal_error"}
		s.f.tap(testUser, testChat, msgID(t, tg0), "hb:abcdef:0o0")
		ctx, cancel := context.WithCancel(context.Background())
		done := runWait(flowWaiter(s.store, s.dir, s.log, r, tgc, slc), ctx)
		eventually(t, "posted step 1", func() bool { p := s.pending(t, "abcdef"); return p.Flow.PostedStep == 1 })
		if n := s.sl.Count("chat.postMessage"); n != 3 {
			t.Errorf("slack posts: %d, want 3 (step 0, failure, retry)", n)
		}
		if n := s.f.count("sendMessage"); n != 2 {
			t.Errorf("telegram sends: %d, want 2", n)
		}
		cancel()
		<-done
	})
	t.Run("every channel fails", func(t *testing.T) {
		s := newSEnv(t)
		tgc, slc := s.flowChan("abcdef"), s.flowSlackChan("abcdef")
		r := addFlow(t, s.store, "abcdef", twoQ(), time.Hour, tgc, slc)
		tg0 := postedOf(t, s.store, "abcdef", 0, "telegram")
		s.sl.APIErrorSeq["chat.postMessage"] = []string{"internal_error", "internal_error", "internal_error"}
		s.f.mu.Lock()
		s.f.failSend = 3
		s.f.mu.Unlock()
		s.f.tap(testUser, testChat, msgID(t, tg0), "hb:abcdef:0o0")
		ctx, cancel := context.WithCancel(context.Background())
		done := runWait(flowWaiter(s.store, s.dir, s.log, r, tgc, slc), ctx)
		eventually(t, "telegram notice", func() bool {
			ed := s.f.editsOf(msgID(t, tg0))
			return len(ed) > 0 && strings.Contains(ed[len(ed)-1], "Could not send")
		})
		time.Sleep(100 * time.Millisecond)
		if ed := s.f.editsOf(msgID(t, tg0)); len(ed) != 2 || !strings.Contains(ed[1], "✅ A") {
			t.Errorf("telegram Q1 edits: %v", ed)
		}
		// The Slack copy, closed "Answered on Telegram", is not reopened.
		if n := s.sl.Count("chat.update"); n != 1 || !strings.Contains(s.updateText(0), "Answered on Telegram") ||
			strings.Contains(s.updateText(0), "Could not send") {
			t.Errorf("slack updates %d: %s", n, s.updateText(0))
		}
		if n := s.f.count("sendMessage"); n != 4 {
			t.Errorf("telegram sends: %d, want 1 + 3 attempts", n)
		}
		if n := s.sl.Count("chat.postMessage"); n != 4 {
			t.Errorf("slack posts: %d, want 1 + 3 attempts", n)
		}
		select {
		case out := <-done:
			t.Fatalf("returned: %+v", out)
		default:
		}
		cancel()
		out := <-done
		if out.Resolved != state.ResolvedTerminal || out.Answer != nil {
			t.Errorf("outcome: %+v", out)
		}
	})
}

func TestFlowNilRequestStillUsesLegacyChoice(t *testing.T) {
	s := newSEnv(t)
	s.addSlack(t, "abcdef", "question", "1.1", 0, time.Hour)
	if err := s.store.Update(func(st *state.State) error {
		r := st.Pending["abcdef"]
		r.Options = 2
		st.Pending["abcdef"] = r
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !s.disp.Handle(context.Background(), tapOf(slUser, slChan, "1.1", "hb:abcdef:o1")) {
		t.Fatal("legacy question tap refused")
	}
	if a := s.pending(t, "abcdef").Answer; a == nil || a.Choice != "o1" {
		t.Errorf("answer: %+v", a)
	}
}

func TestFlowCompletionRetriesFailedAnsweredOnEdit(t *testing.T) {
	s := newSEnv(t)
	tgc, slc := s.flowChan("abcdef"), s.flowSlackChan("abcdef")
	r := addFlow(t, s.store, "abcdef", twoQ(), time.Hour, tgc, slc)
	tg0 := postedOf(t, s.store, "abcdef", 0, "telegram")
	sl0 := postedOf(t, s.store, "abcdef", 0, "slack")
	s.f.mu.Lock()
	s.f.failEdit = 1 // the "Answered on Slack" edit of Telegram's Q1 copy fails
	s.f.mu.Unlock()
	if !s.disp.Handle(context.Background(), tapOf(slUser, slChan, sl0.MessageID, "hb:abcdef:0o1")) {
		t.Fatal("refused")
	}
	done := runWait(flowWaiter(s.store, s.dir, s.log, r, tgc, slc), context.Background())
	eventually(t, "posted step 1", func() bool { return s.pending(t, "abcdef").Flow.PostedStep == 1 })
	sl1 := postedOf(t, s.store, "abcdef", 1, "slack")
	for _, c := range []string{"1t0", "1k"} {
		s.disp.Handle(context.Background(), tapOf(slUser, slChan, sl1.MessageID, "hb:abcdef:"+c))
	}
	out := <-done
	if out.Resolved != state.ResolvedPhone || out.Flow == nil || !out.Flow.Complete() {
		t.Fatalf("outcome: %+v", out)
	}
	ed := s.f.editsOf(msgID(t, tg0))
	if len(ed) != 2 || !strings.Contains(ed[1], "Answered on Slack") || !strings.Contains(ed[1], "First question?") {
		t.Errorf("telegram Q1 edits: %v", ed)
	}
}

// --- Slack typed answers ---

// slackOtherSetup learns the bot's scopes, posts step 0 of f on Slack (with
// Other), taps Other and returns the posted message.
func slackOtherSetup(t *testing.T, s *senv, f qflow.Flow, tapOther bool) qflow.PostedMsg {
	t.Helper()
	if _, _, err := s.api.AuthTest(context.Background()); err != nil {
		t.Fatal(err)
	}
	addFlow(t, s.store, "abcdef", f, time.Hour, s.flowSlackChan("abcdef"))
	m0 := postedOf(t, s.store, "abcdef", 0, "slack")
	if !strings.Contains(marshalOf(m0.Blocks), "hb:abcdef:0x") {
		t.Fatalf("no Other button: %s", m0.Blocks)
	}
	if tapOther {
		s.disp.Handle(context.Background(), tapOf(slUser, slChan, m0.MessageID, "hb:abcdef:0x"))
	}
	return m0
}

func (s *senv) threadPosts() []map[string]any {
	var out []map[string]any
	for _, c := range s.sl.Calls("chat.postMessage") {
		if _, ok := c.Body["thread_ts"]; ok {
			out = append(out, c.Body)
		}
	}
	return out
}

func slackPromptTS(t *testing.T, s *senv) string {
	t.Helper()
	for _, m := range s.pending(t, "abcdef").Flow.Posted {
		if m.Prompt && m.Channel == "slack" {
			return m.MessageID
		}
	}
	t.Fatal("no slack prompt recorded")
	return ""
}

func threadOf(user, ch, ts, text string) slack.ThreadReply {
	return slack.ThreadReply{UserID: user, ChannelID: ch, ThreadTS: ts, TS: "9" + ts, Text: text}
}

func lastContextText(t *testing.T, c slacktest.Call) string {
	t.Helper()
	bl := c.Body["blocks"].([]any)
	last := bl[len(bl)-1].(map[string]any)
	return last["elements"].([]any)[0].(map[string]any)["text"].(string)
}

func TestTypedAnswerSlack(t *testing.T) {
	s := newSEnv(t)
	m0 := slackOtherSetup(t, s, oneQ(), true)
	tp := s.threadPosts()
	if len(tp) != 1 || tp[0]["thread_ts"] != m0.MessageID || tp[0]["text"] != "✍️ Reply in this thread with your answer to question 1/1." {
		t.Fatalf("hint: %v", tp)
	}
	slackPromptTS(t, s)
	if !s.disp.HandleThread(context.Background(), threadOf(slUser, slChan, m0.MessageID, "  Use Redis ")) {
		t.Fatal("reply refused")
	}
	p := s.pending(t, "abcdef")
	if len(p.Flow.Answers) != 1 || p.Flow.Answers[0] != "Use Redis" || p.Answer == nil || p.Answer.Choice != ChoiceComplete ||
		p.Answer.Via() != "slack" || p.Answer.ByID != slUser {
		t.Errorf("state: %+v", p)
	}
	ups := s.sl.Calls("chat.update")
	if len(ups) == 0 || !strings.Contains(lastContextText(t, ups[len(ups)-1]), "✅ Use Redis (from phone") {
		t.Errorf("updates: %d", len(ups))
	}
}

func TestTypedAnswerSlackWithoutOther(t *testing.T) {
	s := newSEnv(t)
	m0 := slackOtherSetup(t, s, oneQ(), false)
	posts := s.sl.Count("chat.postMessage")
	if s.disp.HandleThread(context.Background(), threadOf(slUser, slChan, m0.MessageID, "hi")) ||
		s.sl.Count("chat.postMessage") != posts || len(s.pending(t, "abcdef").Flow.Answers) != 0 {
		t.Error("reply without Other was handled")
	}
}

func TestTypedAnswerSlackAfterTelegramOther(t *testing.T) {
	s := newSEnv(t)
	tgc := s.flowChan("abcdef")
	if _, _, err := s.api.AuthTest(context.Background()); err != nil {
		t.Fatal(err)
	}
	slc := s.flowSlackChan("abcdef")
	addFlow(t, s.store, "abcdef", oneQ(), time.Hour, tgc, slc)
	tg0 := postedOf(t, s.store, "abcdef", 0, "telegram")
	sl0 := postedOf(t, s.store, "abcdef", 0, "slack")
	s.env.disp.Handle(context.Background(), telegram.Callback{ID: "x", FromID: testUser, ChatID: testChat,
		MessageID: msgID(t, tg0), HasMessage: true, Data: "hb:abcdef:0x"})
	posts := s.sl.Count("chat.postMessage")
	if s.disp.HandleThread(context.Background(), threadOf(slUser, slChan, sl0.MessageID, "hi")) ||
		s.disp.HandleThread(context.Background(), threadOf(slUser, slChan, sl0.MessageID, "a\u202eb")) ||
		s.sl.Count("chat.postMessage") != posts || len(s.pending(t, "abcdef").Flow.Answers) != 0 {
		t.Error("slack reply handled while typing via telegram")
	}
}

func TestSlackOtherHiddenWithoutScopes(t *testing.T) {
	s := newSEnv(t)
	s.sl.Scopes = "chat:write,channels:read"
	if _, _, err := s.api.AuthTest(context.Background()); err != nil {
		t.Fatal(err)
	}
	slc := s.flowSlackChan("abcdef")
	if slc.OtherOK() {
		t.Fatal("OtherOK without history scope")
	}
	addFlow(t, s.store, "abcdef", twoQ(), time.Hour, slc)
	m := postedOf(t, s.store, "abcdef", 0, "slack")
	if strings.Contains(marshalOf(m.Blocks), "hb:abcdef:0x") || !strings.Contains(marshalOf(m.Blocks), "hb:abcdef:0o1") {
		t.Errorf("blocks: %s", m.Blocks)
	}
	// A forged Other tap is refused.
	if s.disp.Handle(context.Background(), tapOf(slUser, slChan, m.MessageID, "hb:abcdef:0x")); s.pending(t, "abcdef").Flow.Typing {
		t.Error("Other accepted without a button")
	}
	// Unknown scopes (no call yet) also hide Other.
	if (&SlackChannel{Disp: &SlackDispatcher{API: slack.NewAPI("x"), Channel: slChan}}).OtherOK() {
		t.Error("OtherOK with unknown scopes")
	}
}

func TestSlackThreadProcessAllowedAndStrangers(t *testing.T) {
	s := newSEnv(t)
	m0 := slackOtherSetup(t, s, oneQ(), true)
	ctx := context.Background()
	posts := s.sl.Count("chat.postMessage")
	for _, r := range []slack.ThreadReply{
		threadOf("U9", slChan, m0.MessageID, "evil"), threadOf("U9", slChan, m0.MessageID, "a\u202eb"),
		threadOf(slUser, "C2", m0.MessageID, "evil"), threadOf(slUser, slChan, "", "evil"),
	} {
		if s.disp.HandleThread(ctx, r) {
			t.Fatalf("accepted %+v", r)
		}
	}
	// Allowed by the request, not by this process.
	s.disp.Allowed = []string{"U7"}
	if s.disp.HandleThread(ctx, threadOf(slUser, slChan, m0.MessageID, "hi")) || s.disp.HandleThread(ctx, threadOf(slUser, slChan, m0.MessageID, "a\u202eb")) {
		t.Fatal("user outside d.Allowed handled")
	}
	if s.sl.Count("chat.postMessage") != posts || len(s.pending(t, "abcdef").Flow.Answers) != 0 {
		t.Error("stranger changed something or got a refusal")
	}
}

func TestSlackThreadRefusalThenRetry(t *testing.T) {
	s := newSEnv(t)
	m0 := slackOtherSetup(t, s, oneQ(), true)
	ctx := context.Background()
	posts := len(s.threadPosts())
	for i, text := range []string{"a\u202eb", strings.Repeat("x", 2001), "   "} {
		if s.disp.HandleThread(ctx, threadOf(slUser, slChan, m0.MessageID, text)) {
			t.Fatalf("accepted %d", i)
		}
	}
	tp := s.threadPosts()
	if len(tp) != posts+3 || tp[posts]["thread_ts"] != m0.MessageID {
		t.Fatalf("refusals: %v", tp)
	}
	if txt := tp[posts]["text"].(string); !strings.HasPrefix(txt, "⚠️ Not accepted: contains hidden or unusual characters") ||
		!strings.HasSuffix(txt, ". Reply to the prompt again.") {
		t.Errorf("refusal: %q", txt)
	}
	if p := s.pending(t, "abcdef"); len(p.Flow.Answers) != 0 || !p.Flow.Typing || p.Answer != nil {
		t.Errorf("state changed: %+v", p)
	}
	if !s.disp.HandleThread(ctx, threadOf(slUser, slChan, m0.MessageID, strings.Repeat("é", 2000))) {
		t.Fatal("retry refused")
	}
}

func TestSlackThreadStaleOrOtherRequestIgnored(t *testing.T) {
	s := newSEnv(t)
	slc := s.flowSlackChan("abcdef")
	if _, _, err := s.api.AuthTest(context.Background()); err != nil {
		t.Fatal(err)
	}
	r := addFlow(t, s.store, "abcdef", twoQ(), time.Hour, slc)
	m0 := postedOf(t, s.store, "abcdef", 0, "slack")
	ctx := context.Background()
	s.disp.Handle(ctx, tapOf(slUser, slChan, m0.MessageID, "hb:abcdef:0x"))
	// The user picks an option instead: the flow moves to step 1 and Other again.
	s.disp.Handle(ctx, tapOf(slUser, slChan, m0.MessageID, "hb:abcdef:0o0"))
	flowWaiter(s.store, s.dir, s.log, r, slc).advance(ctx)
	m1 := postedOf(t, s.store, "abcdef", 1, "slack")
	s.disp.Handle(ctx, tapOf(slUser, slChan, m1.MessageID, "hb:abcdef:1x"))
	posts := s.sl.Count("chat.postMessage")
	if s.disp.HandleThread(ctx, threadOf(slUser, slChan, m0.MessageID, "late")) ||
		s.disp.HandleThread(ctx, threadOf(slUser, slChan, m0.MessageID, "a\u202eb")) {
		t.Fatal("reply in a stale step's thread accepted")
	}
	// A reply in the thread of a message that belongs to no request, or to the hint itself.
	if s.disp.HandleThread(ctx, threadOf(slUser, slChan, "1.999", "x")) {
		t.Fatal("unknown thread accepted")
	}
	if s.sl.Count("chat.postMessage") != posts {
		t.Error("refusal sent for a stale thread")
	}
	if p := s.pending(t, "abcdef"); len(p.Flow.Answers) != 1 || p.Flow.Step != 1 || !p.Flow.Typing {
		t.Errorf("state: %+v", p.Flow)
	}
	// Another request's thread is not this request's.
	s.addSlack(t, "zzzzzz", "permission", "5.5", 0, time.Hour)
	if s.disp.HandleThread(ctx, threadOf(slUser, slChan, "5.5", "x")) {
		t.Fatal("permission request thread accepted")
	}
	if !s.disp.HandleThread(ctx, threadOf(slUser, slChan, m1.MessageID, "fine")) {
		t.Fatal("current step reply refused")
	}
}

func TestSlackTypedAnswerEscapedOnce(t *testing.T) {
	s := newSEnv(t)
	m0 := slackOtherSetup(t, s, oneQ(), true)
	if !s.disp.HandleThread(context.Background(), threadOf(slUser, slChan, m0.MessageID, "a<b & c")) {
		t.Fatal("refused")
	}
	if p := s.pending(t, "abcdef"); p.Flow.Answers[0] != "a<b & c" {
		t.Errorf("answers: %q", p.Flow.Answers)
	}
	ups := s.sl.Calls("chat.update")
	if txt := lastContextText(t, ups[len(ups)-1]); !strings.Contains(txt, "✅ a&lt;b &amp; c (from phone") {
		t.Errorf("line: %q", txt)
	}
}

func TestSlackTypedLongAnswerEchoBounded(t *testing.T) {
	s := newSEnv(t)
	m0 := slackOtherSetup(t, s, oneQ(), true)
	long := strings.Repeat("x", 2000)
	if !s.disp.HandleThread(context.Background(), threadOf(slUser, slChan, m0.MessageID, long)) {
		t.Fatal("refused")
	}
	if p := s.pending(t, "abcdef"); p.Flow.Answers[0] != long {
		t.Error("stored answer shortened")
	}
	ups := s.sl.Calls("chat.update")
	if txt := lastContextText(t, ups[len(ups)-1]); strings.Contains(txt, strings.Repeat("x", 400)) || !strings.Contains(txt, "…") {
		t.Errorf("echo not bounded: %d", len(txt))
	}
}

func TestSlackTypedAnswerViaSocket(t *testing.T) {
	s := newSEnv(t)
	slc := s.flowSlackChan("abcdef")
	if _, _, err := s.api.AuthTest(context.Background()); err != nil {
		t.Fatal(err)
	}
	r := addFlow(t, s.store, "abcdef", oneQ(), time.Hour, slc)
	m0 := postedOf(t, s.store, "abcdef", 0, "slack")
	s.sl.Tap(slacktest.Tap{User: slUser, Channel: slChan, TS: m0.MessageID, ActionID: "hb:abcdef:0x"})
	done := runWait(flowWaiter(s.store, s.dir, s.log, r, slc), context.Background())
	eventually(t, "hint", func() bool { return len(s.threadPosts()) == 1 })
	eventually(t, "hint recorded", func() bool {
		for _, m := range s.pending(t, "abcdef").Flow.Posted {
			if m.Prompt {
				return true
			}
		}
		return false
	})
	s.sl.Message(slacktest.Message{User: slUser, Channel: slChan, ThreadTS: m0.MessageID, TS: "77.1", Text: "Use Redis"})
	select {
	case out := <-done:
		if out.Flow == nil || len(out.Flow.Answers) != 1 || out.Flow.Answers[0] != "Use Redis" {
			t.Fatalf("outcome: %+v", out)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("wait did not end")
	}
}

func TestSlackThreadRequestLevelChecks(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(r *state.PendingRequest)
	}{
		{"user not in request AllowedUsers", func(r *state.PendingRequest) { r.Slack.AllowedUsers = []string{"U8"} }},
		{"AuthChannel mismatch", func(r *state.PendingRequest) { r.Slack.AuthChannel = "C9" }},
		{"expired", func(r *state.PendingRequest) { r.Expires = time.Now().Add(-time.Second) }},
		{"answered", func(r *state.PendingRequest) {
			r.Answer = &state.Answer{Choice: ChoiceComplete, ByID: slUser, Channel: state.ChannelSlack}
		}},
		{"resolved", func(r *state.PendingRequest) { r.Resolved = state.ResolvedTerminal }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newSEnv(t)
			m0 := slackOtherSetup(t, s, oneQ(), true)
			if err := s.store.Update(func(st *state.State) error {
				r := st.Pending["abcdef"]
				sm := *r.Slack
				r.Slack = &sm
				tc.mutate(&r)
				st.Pending["abcdef"] = r
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			before := marshalOf(s.pending(t, "abcdef"))
			posts := s.sl.Count("chat.postMessage")
			for _, text := range []string{"hello", "a\u202eb"} {
				if s.disp.HandleThread(context.Background(), threadOf(slUser, slChan, m0.MessageID, text)) {
					t.Fatalf("accepted %q", text)
				}
			}
			if s.sl.Count("chat.postMessage") != posts || s.sl.Count("chat.update") != 0 {
				t.Error("something was posted or edited")
			}
			if after := marshalOf(s.pending(t, "abcdef")); after != before {
				t.Errorf("request changed:\n%s\n%s", before, after)
			}
		})
	}
}

// A toggle on one channel must not let the other channel's copy, which still
// shows the old picks, submit them.
func TestFlowMultiStalePicksAcrossChannels(t *testing.T) {
	setup := func(t *testing.T) (*senv, qflow.PostedMsg, qflow.PostedMsg) {
		s := newSEnv(t)
		f := qflow.Flow{Questions: []qflow.Question{{Text: "Pick?", Labels: []string{"A", "B", "C"}, Descs: []string{"", "", ""}, Multi: true}}}
		addFlow(t, s.store, "abcdef", f, time.Hour, s.flowChan("abcdef"), s.flowSlackChan("abcdef"))
		return s, postedOf(t, s.store, "abcdef", 0, "telegram"), postedOf(t, s.store, "abcdef", 0, "slack")
	}
	tgTap := func(s *senv, m qflow.PostedMsg, c string) bool {
		return s.env.disp.Handle(context.Background(), telegram.Callback{ID: "x", FromID: testUser, ChatID: testChat,
			MessageID: msgID(t, m), HasMessage: true, Data: "hb:abcdef:" + c})
	}

	t.Run("done", func(t *testing.T) {
		s, tg0, sl0 := setup(t)
		if tgTap(s, tg0, "0t0") {
			t.Fatal("toggle reported as an answer")
		}
		tap := tapOf(slUser, slChan, sl0.MessageID, "hb:abcdef:0k")
		if s.disp.Handle(context.Background(), tap) {
			t.Fatal("stale slack Done accepted")
		}
		if eph := s.ephemerals(); len(eph) != 1 || !strings.Contains(eph[0], toastPicksChanged) {
			t.Errorf("notices: %v", eph)
		}
		if up := s.updateText(0); !strings.Contains(up, "☑ A") || !strings.Contains(up, "☐ B") {
			t.Errorf("slack message not redrawn with the current picks: %s", up)
		}
		if p := s.pending(t, "abcdef"); p.Answer != nil || len(p.Flow.Answers) != 0 {
			t.Fatalf("flow changed by a refused tap: %+v", p.Flow)
		}
		if got := postedOf(t, s.store, "abcdef", 0, "slack").Picks; len(got) != 1 || got[0] != 0 {
			t.Errorf("recorded picks: %v", got)
		}
		if !s.disp.Handle(context.Background(), tap) {
			t.Fatal("Done refused after the redraw")
		}
		if p := s.pending(t, "abcdef"); p.Answer == nil || len(p.Flow.Answers) != 1 || p.Flow.Answers[0] != "A" {
			t.Errorf("flow: %+v", p.Flow)
		}
	})

	// Slack offers no Other button here (no history scope), so the roles swap.
	t.Run("other", func(t *testing.T) {
		s, tg0, sl0 := setup(t)
		if s.disp.Handle(context.Background(), tapOf(slUser, slChan, sl0.MessageID, "hb:abcdef:0t0")) {
			t.Fatal("toggle reported as an answer")
		}
		if tgTap(s, tg0, "0x") {
			t.Fatal("stale telegram Other accepted")
		}
		if ts := s.f.toasts(); len(ts) == 0 || ts[len(ts)-1] != toastPicksChanged {
			t.Errorf("toasts: %v", ts)
		}
		if ed := s.f.last("editMessageText"); ed == nil || !strings.Contains(marshalOf(ed["reply_markup"]), "☑ A") {
			t.Errorf("telegram message not redrawn: %v", ed)
		}
		if p := s.pending(t, "abcdef"); p.Flow.Typing || p.Answer != nil || s.f.count("sendMessage") != 1 {
			t.Fatalf("flow changed by a refused tap: %+v", p.Flow)
		}
		tgTap(s, tg0, "0x")
		if p := s.pending(t, "abcdef"); !p.Flow.Typing || p.Flow.TypingVia != state.ChannelTelegram {
			t.Errorf("Other not accepted after the redraw: %+v", p.Flow)
		}
	})
}

// A message posted for a request that was answered meanwhile is closed, not
// recorded.
func TestRecordClosesMessageOfFinishedRequest(t *testing.T) {
	s := newSEnv(t)
	tgc := s.flowChan("abcdef")
	r := addFlow(t, s.store, "abcdef", twoQ(), time.Hour, tgc)
	w := flowWaiter(s.store, s.dir, s.log, r, tgc)
	post := func() qflow.PostedMsg {
		m, err := tgc.Post(context.Background(), flowAlert, *r.Flow, 1)
		if err != nil {
			t.Fatal(err)
		}
		m.Step, m.Channel = 1, state.ChannelTelegram
		return m
	}
	// The step is still 0: a step-1 message is stale.
	m := post()
	if w.record(context.Background(), m) {
		t.Error("stale message recorded")
	}
	if ed := s.f.editsOf(msgID(t, m)); len(ed) != 1 || !strings.Contains(ed[0], LineTerminal) {
		t.Errorf("edits: %v", ed)
	}
	// Resolved by the terminal.
	if err := s.store.Update(func(st *state.State) error {
		p := st.Pending["abcdef"]
		f := p.Flow.Clone()
		f.Step = 1
		p.Flow, p.Resolved = &f, state.ResolvedTerminal
		st.Pending["abcdef"] = p
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	m = post()
	if w.record(context.Background(), m) {
		t.Error("message of a resolved request recorded")
	}
	if ed := s.f.editsOf(msgID(t, m)); len(ed) != 1 || !strings.Contains(ed[0], LineTerminal) {
		t.Errorf("edits: %v", ed)
	}
	for _, p := range s.pending(t, "abcdef").Flow.Posted {
		if p.Step == 1 {
			t.Errorf("recorded: %+v", p)
		}
	}
}
