package reply

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/robbydf/claude-hookbell/internal/channel/telegram"
	"github.com/robbydf/claude-hookbell/internal/logx"
	"github.com/robbydf/claude-hookbell/internal/state"
)

const (
	testToken = "123456:TESTTOKEN"
	testChat  = int64(42)
	testUser  = int64(42)
)

// fakeTG is a minimal Telegram Bot API. getUpdates returns every queued
// update with update_id >= offset immediately.
type fakeTG struct {
	t   *testing.T
	srv *httptest.Server

	mu        sync.Mutex
	updates   []json.RawMessage // index i has update_id i+1
	calls     map[string][]map[string]any
	offsets   []int64
	conflicts int           // answer the next N getUpdates with 409
	editDelay time.Duration // stall editMessageText (set before use)
}

func newFakeTG(t *testing.T) *fakeTG {
	t.Helper()
	f := &fakeTG{t: t, calls: map[string][]map[string]any{}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.handle))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeTG) handle(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	var body map[string]any
	_ = json.Unmarshal(b, &body)
	method := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
	if method == "editMessageText" && f.editDelay > 0 {
		select {
		case <-time.After(f.editDelay):
		case <-r.Context().Done():
		}
	}
	if !strings.Contains(r.URL.Path, "/bot"+testToken+"/") {
		f.t.Errorf("unexpected path %s", r.URL.Path)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls[method] = append(f.calls[method], body)
	switch method {
	case "getUpdates":
		off, _ := body["offset"].(float64)
		f.offsets = append(f.offsets, int64(off))
		if f.conflicts > 0 {
			f.conflicts--
			w.WriteHeader(http.StatusConflict)
			_, _ = io.WriteString(w, `{"ok":false,"error_code":409,"description":"Conflict: terminated by other getUpdates request"}`)
			return
		}
		var out []json.RawMessage
		for i, u := range f.updates {
			if int64(i+1) >= int64(off) {
				out = append(out, u)
			}
		}
		res, _ := json.Marshal(out)
		_, _ = io.WriteString(w, `{"ok":true,"result":`+string(res)+`}`)
	default:
		_, _ = io.WriteString(w, `{"ok":true,"result":true}`)
	}
}

// tap queues a button tap and returns its update_id.
func (f *fakeTG) tap(from, chat, msg int64, data string) int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	id := int64(len(f.updates) + 1)
	u, _ := json.Marshal(map[string]any{"update_id": id, "callback_query": map[string]any{
		"id": "cb" + strconv.FormatInt(id, 10), "data": data, "from": map[string]any{"id": from},
		"message": map[string]any{"message_id": msg, "chat": map[string]any{"id": chat}},
	}})
	f.updates = append(f.updates, u)
	return id
}

func (f *fakeTG) count(method string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls[method])
}

func (f *fakeTG) last(method string) map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.calls[method]
	if len(c) == 0 {
		return nil
	}
	return c[len(c)-1]
}

// toasts returns the text of every answerCallbackQuery, in order.
func (f *fakeTG) toasts() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.calls["answerCallbackQuery"] {
		out = append(out, c["text"].(string))
	}
	return out
}

func (f *fakeTG) notifier() *telegram.Notifier {
	return telegram.New(testToken, strconv.FormatInt(testChat, 10), telegram.WithBaseURL(f.srv.URL))
}

type env struct {
	f     *fakeTG
	store *state.Store
	dir   string
	log   *logx.Logger
	logP  string
	disp  *Dispatcher
}

func newEnv(t *testing.T) *env {
	t.Helper()
	dir := t.TempDir()
	e := &env{f: newFakeTG(t), store: state.Open(filepath.Join(dir, "state")), dir: dir}
	e.logP = filepath.Join(dir, "hb.log")
	e.log = logx.New(e.logP, true)
	e.disp = &Dispatcher{Store: e.store, TG: e.f.notifier(), ChatID: testChat, Allowed: []int64{testUser}, Log: e.log}
	return e
}

var fastTiming = Timing{Tick: 10 * time.Millisecond, PollTimeout: 1, PollGap: 5 * time.Millisecond,
	ErrBackoff: 10 * time.Millisecond, ConflictBackoff: 10 * time.Millisecond}

func (e *env) addPending(t *testing.T, id, kind string, msg int64, ttl time.Duration) state.PendingRequest {
	t.Helper()
	r := state.PendingRequest{ID: id, SessionID: "sess-" + id, Kind: kind, Tool: "Bash", InputHash: "h",
		Created: time.Now(), Expires: time.Now().Add(ttl), ChatID: strconv.FormatInt(testChat, 10),
		MessageID: strconv.FormatInt(msg, 10), Text: "<b>orig " + id + "</b>",
		AllowedUsers: []int64{testUser}, AuthChatID: testChat}
	if err := e.store.Update(func(s *state.State) error { s.Pending[id] = r; return nil }); err != nil {
		t.Fatal(err)
	}
	return r
}

func (e *env) pending(t *testing.T, id string) state.PendingRequest {
	t.Helper()
	s, err := e.store.Read()
	if err != nil {
		t.Fatal(err)
	}
	return s.Pending[id]
}

func (e *env) waiter(id string, r state.PendingRequest) *Waiter {
	ch := &TelegramChannel{Store: e.store, TG: e.f.notifier(), Disp: e.disp, Log: e.log,
		ChatID: r.ChatID, MessageID: r.MessageID, Text: r.Text}
	return &Waiter{ID: id, Expires: r.Expires, Store: e.store, Channels: []Channel{ch},
		LockDir: e.dir, Log: e.log, Timing: fastTiming}
}

func (e *env) logText() string {
	b, _ := os.ReadFile(e.logP)
	return string(b)
}

func TestDispatchValidation(t *testing.T) {
	tests := []struct {
		name       string
		from, chat int64
		msg        int64
		data       string
		prep       func(*state.State)
		toast      string
		accepted   bool
	}{
		{name: "allowed tap", from: testUser, chat: testChat, msg: 7, data: "hb:abcdef:a", toast: "Allowed", accepted: true},
		{name: "deny tap", from: testUser, chat: testChat, msg: 7, data: "hb:abcdef:d", toast: "Denied", accepted: true},
		{name: "wrong user", from: 999, chat: testChat, msg: 7, data: "hb:abcdef:a", toast: "Not allowed"},
		{name: "wrong chat", from: testUser, chat: -5, msg: 7, data: "hb:abcdef:a", toast: "Not allowed"},
		{name: "wrong message", from: testUser, chat: testChat, msg: 8, data: "hb:abcdef:a", toast: "Expired"},
		{name: "unknown id", from: testUser, chat: testChat, msg: 7, data: "hb:zzzzzz:a", toast: "Expired"},
		{name: "garbage data", from: testUser, chat: testChat, msg: 7, data: "nonsense", toast: "Expired"},
		{name: "bad choice for kind", from: testUser, chat: testChat, msg: 7, data: "hb:abcdef:o1", toast: "Expired"},
		{name: "question option out of range", from: testUser, chat: testChat, msg: 7, data: "hb:abcdef:o2", toast: "Not allowed",
			prep: func(s *state.State) {
				r := s.Pending["abcdef"]
				r.Kind, r.Options = "question", 2
				s.Pending["abcdef"] = r
			}},
		{name: "question option in range", from: testUser, chat: testChat, msg: 7, data: "hb:abcdef:o1", toast: "Answer sent", accepted: true,
			prep: func(s *state.State) {
				r := s.Pending["abcdef"]
				r.Kind, r.Options = "question", 2
				s.Pending["abcdef"] = r
			}},
		{name: "resolved in terminal", from: testUser, chat: testChat, msg: 7, data: "hb:abcdef:a", toast: "Expired",
			prep: func(s *state.State) {
				r := s.Pending["abcdef"]
				r.Resolved = state.ResolvedTerminal
				s.Pending["abcdef"] = r
			}},
		{name: "expired", from: testUser, chat: testChat, msg: 7, data: "hb:abcdef:a", toast: "Expired",
			prep: func(s *state.State) {
				r := s.Pending["abcdef"]
				r.Expires = time.Now().Add(-time.Second)
				s.Pending["abcdef"] = r
			}},
		{name: "already answered", from: testUser, chat: testChat, msg: 7, data: "hb:abcdef:d", toast: "Already answered",
			prep: func(s *state.State) {
				r := s.Pending["abcdef"]
				r.Answer = &state.Answer{Choice: "a", By: testUser}
				s.Pending["abcdef"] = r
			}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.addPending(t, "abcdef", "permission", 7, time.Hour)
			if tc.prep != nil {
				if err := e.store.Update(func(s *state.State) error { tc.prep(s); return nil }); err != nil {
					t.Fatal(err)
				}
			}
			before := e.pending(t, "abcdef")
			got := e.disp.Handle(context.Background(), telegram.Callback{ID: "cbx", FromID: tc.from, Data: tc.data,
				ChatID: tc.chat, MessageID: tc.msg, HasMessage: true})
			if got != tc.accepted {
				t.Errorf("accepted = %v", got)
			}
			if ts := e.f.toasts(); len(ts) != 1 || ts[0] != tc.toast {
				t.Errorf("toasts = %v, want [%s]", ts, tc.toast)
			}
			after := e.pending(t, "abcdef")
			if tc.accepted {
				_, choice, _ := ParseCallbackData(tc.data)
				if after.Answer == nil || after.Answer.Choice != choice || after.Answer.By != testUser || after.Text != "" {
					t.Errorf("state after accept: %+v", after)
				}
				ed := e.f.last("editMessageText")
				if ed == nil || !strings.Contains(ed["text"].(string), "<b>orig abcdef</b>") || !strings.Contains(ed["text"].(string), "from phone") {
					t.Errorf("edit: %v", ed)
				}
				if kb, ok := ed["reply_markup"].(map[string]any); !ok || len(kb["inline_keyboard"].([]any)) != 0 {
					t.Errorf("keyboard not removed: %v", ed["reply_markup"])
				}
				if !strings.Contains(e.logText(), `"msg":"reply"`) || !strings.Contains(e.logText(), `"choice":"`+choice+`"`) {
					t.Errorf("audit line missing:\n%s", e.logText())
				}
				if strings.Contains(e.logText(), "orig abcdef") {
					t.Error("message content leaked into the log")
				}
			} else {
				if (after.Answer == nil) != (before.Answer == nil) {
					t.Errorf("answer changed: %+v", after.Answer)
				}
				if e.f.count("editMessageText") != 0 {
					t.Error("message edited for a rejected tap")
				}
			}
		})
	}
}

func TestDispatchMessageWithoutRefIsRefused(t *testing.T) {
	e := newEnv(t)
	e.addPending(t, "abcdef", "permission", 7, time.Hour)
	if e.disp.Handle(context.Background(), telegram.Callback{ID: "x", FromID: testUser, Data: "hb:abcdef:a"}) {
		t.Fatal("accepted a tap without message")
	}
	if ts := e.f.toasts(); len(ts) != 1 || ts[0] != "Not allowed" {
		t.Errorf("toasts: %v", ts)
	}
}

func TestDoubleTapSingleUse(t *testing.T) {
	e := newEnv(t)
	e.addPending(t, "abcdef", "permission", 7, time.Hour)
	cb := func(data string) telegram.Callback {
		return telegram.Callback{ID: "c", FromID: testUser, Data: data, ChatID: testChat, MessageID: 7, HasMessage: true}
	}
	if !e.disp.Handle(context.Background(), cb("hb:abcdef:a")) {
		t.Fatal("first tap refused")
	}
	if e.disp.Handle(context.Background(), cb("hb:abcdef:d")) {
		t.Fatal("second tap accepted")
	}
	if got := e.pending(t, "abcdef").Answer.Choice; got != "a" {
		t.Errorf("answer = %s", got)
	}
	if ts := e.f.toasts(); len(ts) != 2 || ts[1] != "Already answered" {
		t.Errorf("toasts: %v", ts)
	}
}

func TestWaitPhoneAnswer(t *testing.T) {
	e := newEnv(t)
	r := e.addPending(t, "abcdef", "permission", 7, time.Hour)
	e.f.tap(testUser, testChat, 7, "hb:abcdef:a")
	out := e.waiter("abcdef", r).Wait(context.Background())
	if out.Resolved != state.ResolvedPhone || out.Answer == nil || out.Answer.Choice != "a" {
		t.Fatalf("outcome: %+v", out)
	}
	if got := e.pending(t, "abcdef"); got.Resolved != state.ResolvedPhone || got.Text != "" {
		t.Errorf("state: %+v", got)
	}
	if e.f.count("editMessageText") != 1 {
		t.Errorf("edits = %d, want 1 (dispatcher only)", e.f.count("editMessageText"))
	}
}

func TestOffsetPersistedAndNotReplayed(t *testing.T) {
	e := newEnv(t)
	// A stale tap for an unknown request, then the real one.
	e.f.tap(testUser, testChat, 1, "hb:zzzzzz:a")
	r := e.addPending(t, "abcdef", "permission", 7, time.Hour)
	e.f.tap(testUser, testChat, 7, "hb:abcdef:d")
	if out := e.waiter("abcdef", r).Wait(context.Background()); out.Answer == nil || out.Answer.Choice != "d" {
		t.Fatalf("outcome: %+v", out)
	}
	if got := e.pending(t, "abcdef"); got.Answer == nil {
		t.Fatal("no answer")
	}
	s, _ := e.store.Read()
	if s.TelegramOffset != 3 {
		t.Fatalf("persisted offset = %d, want 3", s.TelegramOffset)
	}
	// A second waiter (a new process) starts from the stored offset: the old
	// updates are not fetched again, so the answered tap is not replayed.
	toasts := len(e.f.toasts())
	r2 := e.addPending(t, "ghijkl", "permission", 8, 150*time.Millisecond)
	out := e.waiter("ghijkl", r2).Wait(context.Background())
	if out.Resolved != state.ResolvedExpired {
		t.Fatalf("outcome: %+v", out)
	}
	e.f.mu.Lock()
	defer e.f.mu.Unlock()
	last := e.f.offsets[len(e.f.offsets)-1]
	if last != 3 {
		t.Errorf("second waiter polled with offset %d, want 3", last)
	}
	if got := len(e.f.calls["answerCallbackQuery"]); got != toasts {
		t.Errorf("updates were replayed: %d new toasts", got-toasts)
	}
}

func TestLeaderDispatchesForOtherRequests(t *testing.T) {
	e := newEnv(t)
	ra := e.addPending(t, "aaaaaa", "permission", 11, time.Hour)
	rb := e.addPending(t, "bbbbbb", "question", 12, time.Hour)
	if err := e.store.Update(func(s *state.State) error {
		r := s.Pending["bbbbbb"]
		r.Options = 2
		s.Pending["bbbbbb"] = r
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	e.f.tap(testUser, testChat, 12, "hb:bbbbbb:o1")
	e.f.tap(testUser, testChat, 11, "hb:aaaaaa:d")

	var wg sync.WaitGroup
	outs := make([]Outcome, 2)
	for i, p := range []struct {
		id string
		r  state.PendingRequest
	}{{"aaaaaa", ra}, {"bbbbbb", rb}} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			outs[i] = e.waiter(p.id, p.r).Wait(context.Background())
		}()
	}
	wg.Wait()
	if outs[0].Answer == nil || outs[0].Answer.Choice != "d" || outs[1].Answer == nil || outs[1].Answer.Choice != "o1" {
		t.Fatalf("outcomes: %+v", outs)
	}
	if e.f.count("editMessageText") != 2 {
		t.Errorf("edits = %d", e.f.count("editMessageText"))
	}
}

func TestLeadershipHandover(t *testing.T) {
	e := newEnv(t)
	ra := e.addPending(t, "aaaaaa", "permission", 11, time.Hour)
	rb := e.addPending(t, "bbbbbb", "permission", 12, time.Hour)
	// A is answered first and exits; B then has to take over polling.
	e.f.tap(testUser, testChat, 11, "hb:aaaaaa:a")
	outB := make(chan Outcome, 1)
	ctxA, cancelA := context.WithCancel(context.Background())
	defer cancelA()
	outA := make(chan Outcome, 1)
	go func() { outA <- e.waiter("aaaaaa", ra).Wait(ctxA) }()
	go func() { outB <- e.waiter("bbbbbb", rb).Wait(context.Background()) }()
	select {
	case o := <-outA:
		if o.Resolved != state.ResolvedPhone {
			t.Fatalf("A: %+v", o)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("A never answered")
	}
	// Whoever led, B must still get its answer after A is gone.
	e.f.tap(testUser, testChat, 12, "hb:bbbbbb:d")
	select {
	case o := <-outB:
		if o.Answer == nil || o.Answer.Choice != "d" {
			t.Fatalf("B: %+v", o)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("B never answered after handover")
	}
}

func TestWaitCancelIsTerminal(t *testing.T) {
	e := newEnv(t)
	r := e.addPending(t, "abcdef", "permission", 7, time.Hour)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan Outcome, 1)
	go func() { done <- e.waiter("abcdef", r).Wait(ctx) }()
	time.Sleep(50 * time.Millisecond)
	cancel()
	select {
	case out := <-done:
		if out.Resolved != state.ResolvedTerminal || out.Answer != nil {
			t.Fatalf("outcome: %+v", out)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Wait ignored cancellation")
	}
	if got := e.pending(t, "abcdef"); got.Resolved != state.ResolvedTerminal || got.Text != "" {
		t.Errorf("state: %+v", got)
	}
	ed := e.f.last("editMessageText")
	if ed == nil || !strings.Contains(ed["text"].(string), LineTerminal) || !strings.Contains(ed["text"].(string), "orig abcdef") {
		t.Errorf("edit: %v", ed)
	}
	if _, ok := ed["reply_markup"].(map[string]any); !ok {
		t.Error("keyboard not removed")
	}
	// A late tap is now refused.
	if e.disp.Handle(context.Background(), telegram.Callback{ID: "c", FromID: testUser, Data: "hb:abcdef:a", ChatID: testChat, MessageID: 7, HasMessage: true}) {
		t.Error("late tap accepted")
	}
	if ts := e.f.toasts(); ts[len(ts)-1] != "Expired" {
		t.Errorf("toasts: %v", ts)
	}
}

func TestWaitCancelAfterAnswerKeepsAnswer(t *testing.T) {
	e := newEnv(t)
	r := e.addPending(t, "abcdef", "permission", 7, time.Hour)
	e.disp.Handle(context.Background(), telegram.Callback{ID: "c", FromID: testUser, Data: "hb:abcdef:a", ChatID: testChat, MessageID: 7, HasMessage: true})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	w := e.waiter("abcdef", r)
	w.Channels = nil // no polling: only the finish race matters
	out := w.Wait(ctx)
	if out.Resolved != state.ResolvedPhone || out.Answer == nil || out.Answer.Choice != "a" {
		t.Fatalf("an accepted answer must win over cancellation: %+v", out)
	}
}

func TestWaitTimeoutExpires(t *testing.T) {
	e := newEnv(t)
	r := e.addPending(t, "abcdef", "permission", 7, 100*time.Millisecond)
	start := time.Now()
	out := e.waiter("abcdef", r).Wait(context.Background())
	if out.Resolved != state.ResolvedExpired || out.Answer != nil {
		t.Fatalf("outcome: %+v", out)
	}
	if time.Since(start) > 3*time.Second {
		t.Error("took too long")
	}
	ed := e.f.last("editMessageText")
	if ed == nil || !strings.Contains(ed["text"].(string), LineExpired) {
		t.Errorf("edit: %v", ed)
	}
	if got := e.pending(t, "abcdef"); got.Resolved != state.ResolvedExpired {
		t.Errorf("state: %+v", got)
	}
}

func TestWaitSeesToolDone(t *testing.T) {
	e := newEnv(t)
	r := e.addPending(t, "abcdef", "permission", 7, time.Hour)
	done := make(chan Outcome, 1)
	go func() { done <- e.waiter("abcdef", r).Wait(context.Background()) }()
	time.Sleep(50 * time.Millisecond)
	err := e.store.Update(func(s *state.State) error {
		if _, ok := MarkTerminal(s, "sess-abcdef", "Bash", "h", time.Now()); !ok {
			t.Error("no match")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case out := <-done:
		if out.Resolved != state.ResolvedTerminal {
			t.Fatalf("outcome: %+v", out)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("waiter did not notice tool-done")
	}
	if ed := e.f.last("editMessageText"); ed == nil || !strings.Contains(ed["text"].(string), LineTerminal) {
		t.Errorf("edit: %v", ed)
	}
}

func TestConflictBacksOffAndRecovers(t *testing.T) {
	e := newEnv(t)
	e.f.conflicts = 3
	r := e.addPending(t, "abcdef", "permission", 7, time.Hour)
	e.f.tap(testUser, testChat, 7, "hb:abcdef:a")
	out := e.waiter("abcdef", r).Wait(context.Background())
	if out.Resolved != state.ResolvedPhone {
		t.Fatalf("outcome: %+v", out)
	}
	if !strings.Contains(e.logText(), "conflict") {
		t.Errorf("409 not logged:\n%s", e.logText())
	}
}

func TestPollerLockReleasedAfterWait(t *testing.T) {
	e := newEnv(t)
	r := e.addPending(t, "abcdef", "permission", 7, 80*time.Millisecond)
	e.waiter("abcdef", r).Wait(context.Background())
	// If the lock leaked, this second wait could not lead and would never poll.
	r2 := e.addPending(t, "ghijkl", "permission", 8, time.Hour)
	e.f.tap(testUser, testChat, 8, "hb:ghijkl:a")
	done := make(chan Outcome, 1)
	go func() { done <- e.waiter("ghijkl", r2).Wait(context.Background()) }()
	select {
	case out := <-done:
		if out.Resolved != state.ResolvedPhone {
			t.Fatalf("outcome: %+v", out)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("lock was not released")
	}
}

func TestWaitCleanupIsBoundedWhenTelegramStalls(t *testing.T) {
	e := newEnv(t)
	e.f.editDelay = 30 * time.Second
	r := e.addPending(t, "abcdef", "permission", 7, time.Hour)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan Outcome, 1)
	go func() { done <- e.waiter("abcdef", r).Wait(ctx) }()
	time.Sleep(50 * time.Millisecond)
	start := time.Now()
	cancel()
	select {
	case out := <-done:
		if out.Resolved != state.ResolvedTerminal {
			t.Fatalf("outcome: %+v", out)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cleanup after a signal is not bounded")
	}
	if d := time.Since(start); d > 3500*time.Millisecond {
		t.Errorf("cleanup took %v, want about 2s at most", d)
	}
}

func TestWaitExpiresOnWallClockJump(t *testing.T) {
	e := newEnv(t)
	r := e.addPending(t, "abcdef", "permission", 7, time.Hour)
	w := e.waiter("abcdef", r)
	// The monotonic timer still has an hour to go, but the wall clock jumped
	// past the expiry (suspend, clock change).
	w.Now = func() time.Time { return r.Expires.Add(time.Second) }
	done := make(chan Outcome, 1)
	go func() { done <- w.Wait(context.Background()) }()
	select {
	case out := <-done:
		if out.Resolved != state.ResolvedExpired {
			t.Fatalf("outcome: %+v", out)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Wait kept waiting after the wall-clock expiry")
	}
	ed := e.f.last("editMessageText")
	if ed == nil || !strings.Contains(ed["text"].(string), LineExpired) {
		t.Errorf("edit: %v", ed)
	}
	if got := e.pending(t, "abcdef"); got.Resolved != state.ResolvedExpired {
		t.Errorf("state: %+v", got)
	}
}

func TestWaitClosingEditWhenRequestVanishes(t *testing.T) {
	e := newEnv(t)
	r := e.addPending(t, "abcdef", "permission", 7, time.Hour)
	w := e.waiter("abcdef", r)
	done := make(chan Outcome, 1)
	go func() { done <- w.Wait(context.Background()) }()
	time.Sleep(50 * time.Millisecond)
	if err := e.store.Update(func(s *state.State) error { delete(s.Pending, "abcdef"); return nil }); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Wait ignored the vanished request")
	}
	ed := e.f.last("editMessageText")
	if ed == nil || !strings.Contains(ed["text"].(string), "orig abcdef") || ed["message_id"] != float64(7) {
		t.Errorf("edit: %v", ed)
	}
}

func TestDispatchUsesRequestAuthorizationNotOnlyLeaders(t *testing.T) {
	// The polling process (e.Disp) allows testUser and testChat. A request
	// created under a configuration that did not allow that user must refuse.
	tests := []struct {
		name string
		prep func(*state.PendingRequest)
	}{
		{"user missing from the request's list", func(r *state.PendingRequest) { r.AllowedUsers = []int64{777} }},
		{"empty list on the request", func(r *state.PendingRequest) { r.AllowedUsers = nil }},
		{"other configured chat", func(r *state.PendingRequest) { r.AuthChatID = -5 }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.addPending(t, "abcdef", "permission", 7, time.Hour)
			if err := e.store.Update(func(s *state.State) error {
				r := s.Pending["abcdef"]
				tc.prep(&r)
				s.Pending["abcdef"] = r
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			ok := e.disp.Handle(context.Background(), telegram.Callback{ID: "c", FromID: testUser, Data: "hb:abcdef:a",
				ChatID: testChat, MessageID: 7, HasMessage: true})
			if ok || e.pending(t, "abcdef").Answer != nil {
				t.Fatal("tap accepted although the request's own authorization refuses it")
			}
			if ts := e.f.toasts(); len(ts) != 1 || ts[0] != "Not allowed" {
				t.Errorf("toasts: %v", ts)
			}
		})
	}
	// And the leader's own list still applies to a request that would allow the user.
	e := newEnv(t)
	e.addPending(t, "abcdef", "permission", 7, time.Hour)
	e.disp.Allowed = []int64{1}
	if e.disp.Handle(context.Background(), telegram.Callback{ID: "c", FromID: testUser, Data: "hb:abcdef:a",
		ChatID: testChat, MessageID: 7, HasMessage: true}) {
		t.Fatal("tap accepted from a user the leader does not allow")
	}
}

func TestWaitIgnoresAnswerFromUserNotAllowedByRequest(t *testing.T) {
	e := newEnv(t)
	r := e.addPending(t, "abcdef", "permission", 7, time.Hour)
	// A tampered state file: an answer by a user the request never allowed.
	if err := e.store.Update(func(s *state.State) error {
		p := s.Pending["abcdef"]
		p.Answer = &state.Answer{Choice: "a", By: 999, At: time.Now()}
		s.Pending["abcdef"] = p
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	out := e.waiter("abcdef", r).Wait(context.Background())
	if out.Answer != nil {
		t.Fatalf("forged answer was honoured: %+v", out)
	}
	if !strings.Contains(e.logText(), "ignoring answer") {
		t.Errorf("no error logged:\n%s", e.logText())
	}
	if got := e.pending(t, "abcdef"); got.Answer != nil || got.Resolved == "" {
		t.Errorf("request after: %+v", got)
	}
}

func TestPollGapFloor(t *testing.T) {
	e := newEnv(t)
	r := e.addPending(t, "abcdef", "permission", 7, 700*time.Millisecond)
	w := e.waiter("abcdef", r)
	w.Timing = Timing{Tick: 10 * time.Millisecond, PollTimeout: 1, MinPollInterval: 120 * time.Millisecond,
		ErrBackoff: 10 * time.Millisecond, ConflictBackoff: 10 * time.Millisecond}
	w.Wait(context.Background())
	e.f.mu.Lock()
	n := len(e.f.calls["getUpdates"])
	e.f.mu.Unlock()
	// getUpdates answers at once here; without a floor this would be hundreds of calls.
	if n < 2 || n > 8 {
		t.Errorf("getUpdates calls in 700ms with a 120ms floor: %d", n)
	}
}

func TestAuditLineHasSessionHashAndMessage(t *testing.T) {
	e := newEnv(t)
	e.addPending(t, "abcdef", "permission", 7, time.Hour)
	if err := e.store.Update(func(s *state.State) error {
		r := s.Pending["abcdef"]
		r.SessionID = "0123456789abcdef-long-session"
		r.InputHash = "0123456789abcdef0123456789abcdef"
		s.Pending["abcdef"] = r
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	e.disp.Handle(context.Background(), telegram.Callback{ID: "c", FromID: testUser, Data: "hb:abcdef:a",
		ChatID: testChat, MessageID: 7, HasMessage: true})
	log := e.logText()
	for _, want := range []string{`"session":"01234567"`, `"input_hash":"0123456789ab"`, `"message":7`} {
		if !strings.Contains(log, want) {
			t.Errorf("missing %s in audit line:\n%s", want, log)
		}
	}
	if strings.Contains(log, "long-session") || strings.Contains(log, "0123456789abc") {
		t.Errorf("audit line carries more than the prefixes:\n%s", log)
	}
}

func TestOffsetResetWhenBotChanges(t *testing.T) {
	e := newEnv(t)
	// An offset left by another bot must not skip this bot's updates.
	err := e.store.Update(func(s *state.State) error {
		s.TelegramOffset, s.TelegramBotID = 500, "999999"
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	r := e.addPending(t, "abcdef", "permission", 7, time.Hour)
	e.f.tap(testUser, testChat, 7, "hb:abcdef:a")
	if out := e.waiter("abcdef", r).Wait(context.Background()); out.Answer == nil {
		t.Fatalf("outcome: %+v", out)
	}
	e.f.mu.Lock()
	first := e.f.offsets[0]
	e.f.mu.Unlock()
	if first != 0 {
		t.Errorf("first poll used offset %d, want 0", first)
	}
	s, _ := e.store.Read()
	if s.TelegramBotID != "123456" || s.TelegramOffset != 2 {
		t.Errorf("state: bot %q offset %d", s.TelegramBotID, s.TelegramOffset)
	}
}

func TestPanicInDispatcherDoesNotEscape(t *testing.T) {
	e := newEnv(t)
	r := e.addPending(t, "abcdef", "permission", 7, 400*time.Millisecond)
	e.f.tap(testUser, testChat, 7, "hb:abcdef:a")
	w := e.waiter("abcdef", r)
	w.Channels[0].(*TelegramChannel).Disp = &Dispatcher{Store: nil, TG: e.f.notifier(), ChatID: testChat, Allowed: []int64{testUser}, Log: e.log} // nil store panics
	out := w.Wait(context.Background())
	if out.Resolved != state.ResolvedExpired {
		t.Fatalf("outcome: %+v", out)
	}
	if !strings.Contains(e.logText(), "panic handling a tap") {
		t.Errorf("panic not logged:\n%s", e.logText())
	}
}

// A hold placeholder (an unresolved request without a message, written while
// respond holds a request for an active user) must not be answerable from the
// phone, and the existing terminal paths must resolve it.
func TestHoldPlaceholderIsInertAndResolvable(t *testing.T) {
	newPlaceholder := func(e *env) {
		err := e.store.Update(func(s *state.State) error {
			s.Pending["hold01"] = state.PendingRequest{ID: "hold01", SessionID: "sess-h", Kind: "permission",
				Tool: "Bash", InputHash: "h", Created: time.Now(), Expires: time.Now().Add(time.Hour)}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	e := newEnv(t)
	newPlaceholder(e)
	// A tap naming the placeholder's ID from the right user and chat, for any
	// message, is refused and edits nothing.
	for _, msg := range []int64{0, 7} {
		got := e.disp.Handle(context.Background(), telegram.Callback{ID: "cb", FromID: testUser, Data: "hb:hold01:a",
			ChatID: testChat, MessageID: msg, HasMessage: true})
		if got {
			t.Errorf("msg %d: placeholder accepted a tap", msg)
		}
	}
	if p := e.pending(t, "hold01"); p.Answer != nil || p.Resolved != "" {
		t.Errorf("placeholder changed by taps: %+v", p)
	}
	if e.f.count("editMessageText") != 0 {
		t.Error("message edited for a placeholder")
	}

	// tool-done path.
	var id string
	var ok bool
	if err := e.store.Update(func(s *state.State) error {
		id, ok = MarkTerminal(s, "sess-h", "Bash", "h", time.Now())
		return nil
	}); err != nil || !ok || id != "hold01" {
		t.Fatalf("MarkTerminal: %v %v %v", id, ok, err)
	}
	if e.pending(t, "hold01").Resolved != state.ResolvedTerminal {
		t.Error("placeholder not resolved by tool-done")
	}

	// finished / turn-start path.
	e2 := newEnv(t)
	newPlaceholder(e2)
	var ids []string
	if err := e2.store.Update(func(s *state.State) error {
		ids = ResolveSession(s, "sess-h", time.Now())
		return nil
	}); err != nil || len(ids) != 1 {
		t.Fatalf("ResolveSession: %v %v", ids, err)
	}
}
