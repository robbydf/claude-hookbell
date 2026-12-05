package reply

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/robbydf/claude-hookbell/internal/channel/slack"
	"github.com/robbydf/claude-hookbell/internal/channel/slack/slacktest"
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
