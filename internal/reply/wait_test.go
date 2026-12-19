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

	"github.com/robbydf/claude-hookbell/internal/channel"
	"github.com/robbydf/claude-hookbell/internal/channel/telegram"
	"github.com/robbydf/claude-hookbell/internal/event"
	"github.com/robbydf/claude-hookbell/internal/logx"
	"github.com/robbydf/claude-hookbell/internal/reply/qflow"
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
	failSend  int           // fail the next N sendMessage calls
	failEdit  int           // fail the next N editMessageText calls
	nextMsg   int64         // message_id of the last sendMessage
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
	case "editMessageText":
		if f.failEdit > 0 {
			f.failEdit--
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, `{"ok":false,"error_code":500,"description":"Internal Server Error"}`)
			return
		}
		_, _ = io.WriteString(w, `{"ok":true,"result":true}`)
	case "sendMessage":
		if f.failSend > 0 {
			f.failSend--
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, `{"ok":false,"error_code":500,"description":"Internal Server Error"}`)
			return
		}
		if f.nextMsg == 0 {
			f.nextMsg = 1000
		}
		f.nextMsg++
		_, _ = io.WriteString(w, `{"ok":true,"result":{"message_id":`+strconv.FormatInt(f.nextMsg, 10)+`,"chat":{"id":42}}}`)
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

// --- question flows ---

var flowAlert = event.Alert{Kind: event.KindQuestion, Project: "proj", Message: "Claude has a question for you", Tool: "AskUserQuestion"}

// twoQ is a flow with a single-select and a multi-select question.
func twoQ() qflow.Flow {
	return qflow.Flow{Questions: []qflow.Question{
		{Text: "First question?", Labels: []string{"A", "B", "C"}, Descs: []string{"", "", ""}},
		{Text: "Second question?", Labels: []string{"A", "B", "C"}, Descs: []string{"", "", ""}, Multi: true},
	}}
}

func (e *env) flowChan(id string) *TelegramChannel {
	return &TelegramChannel{Store: e.store, TG: e.f.notifier(), Disp: e.disp, Log: e.log, ReqID: id, Level: channel.LevelFull}
}

// addFlow posts step 0 of f on every channel (as respond does) and stores the request.
func addFlow(t *testing.T, store *state.Store, id string, f qflow.Flow, ttl time.Duration, chans ...Channel) state.PendingRequest {
	t.Helper()
	r := state.PendingRequest{ID: id, SessionID: "sess-" + id, Kind: string(event.KindQuestion), Tool: ToolAskUserQuestion,
		InputHash: "h", Created: time.Now(), Expires: time.Now().Add(ttl)}
	for _, ch := range chans {
		m, err := ch.Post(context.Background(), flowAlert, f, 0)
		if err != nil {
			t.Fatalf("post step 0 on %s: %v", ch.Name(), err)
		}
		f.Posted = append(f.Posted, m)
		switch ch.Name() {
		case state.ChannelTelegram:
			r.AllowedUsers, r.AuthChatID = []int64{testUser}, testChat
		case state.ChannelSlack:
			r.Slack = &state.SlackMessage{AuthChannel: slChan, AllowedUsers: []string{slUser}}
		}
	}
	r.Flow = &f
	if err := store.Update(func(s *state.State) error { s.Pending[id] = r; return nil }); err != nil {
		t.Fatal(err)
	}
	return r
}

func flowWaiter(store *state.Store, dir string, log *logx.Logger, r state.PendingRequest, chans ...Channel) *Waiter {
	return &Waiter{ID: r.ID, Expires: r.Expires, Store: store, Channels: chans, LockDir: dir, Log: log,
		Timing: slackFast, Alert: flowAlert, FlowMode: true}
}

// posted returns the flow's posted message for (step, channel).
func postedOf(t *testing.T, store *state.Store, id string, step int, ch string) qflow.PostedMsg {
	t.Helper()
	s, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	r := s.Pending[id]
	if r.Flow != nil {
		for _, m := range r.Flow.Posted {
			if m.Step == step && m.Channel == ch && !m.Prompt {
				return m
			}
		}
	}
	t.Fatalf("no posted message for step %d on %s", step, ch)
	return qflow.PostedMsg{}
}

func msgID(t *testing.T, m qflow.PostedMsg) int64 {
	t.Helper()
	n, err := strconv.ParseInt(m.MessageID, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// editsOf returns the texts of the editMessageText calls for message id.
func (f *fakeTG) editsOf(id int64) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.calls["editMessageText"] {
		if c["message_id"] == float64(id) {
			out = append(out, c["text"].(string))
		}
	}
	return out
}

func (f *fakeTG) sentTexts() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.calls["sendMessage"] {
		out = append(out, c["text"].(string))
	}
	return out
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func runWait(w *Waiter, ctx context.Context) <-chan Outcome {
	done := make(chan Outcome, 1)
	go func() { done <- w.Wait(ctx) }()
	return done
}

func TestFlowTwoQuestionsTelegram(t *testing.T) {
	e := newEnv(t)
	ch := e.flowChan("abcdef")
	r := addFlow(t, e.store, "abcdef", twoQ(), time.Hour, ch)
	m0 := postedOf(t, e.store, "abcdef", 0, "telegram")
	if !strings.Contains(m0.Text, "Question 1/2") || !strings.Contains(m0.Text, "First question?") {
		t.Errorf("step 0 text: %s", m0.Text)
	}
	e.f.tap(testUser, testChat, msgID(t, m0), "hb:abcdef:0o1")
	done := runWait(flowWaiter(e.store, e.dir, e.log, r, ch), context.Background())
	eventually(t, "question 2", func() bool { return e.f.count("sendMessage") == 2 })
	if txt := e.f.sentTexts()[1]; !strings.Contains(txt, "Question 2/2") || !strings.Contains(txt, "Second question?") {
		t.Errorf("step 1 text: %s", txt)
	}
	eventually(t, "step 0 edit", func() bool { return len(e.f.editsOf(msgID(t, m0))) == 1 })
	if ed := e.f.editsOf(msgID(t, m0)); len(ed) != 1 || !strings.Contains(ed[0], "✅ B") || !strings.Contains(ed[0], "First question?") {
		t.Errorf("step 0 edits: %v", ed)
	}
	select {
	case out := <-done:
		t.Fatalf("returned early: %+v", out)
	case <-time.After(50 * time.Millisecond):
	}
	m1 := postedOf(t, e.store, "abcdef", 1, "telegram")
	for _, c := range []string{"1t0", "1t2", "1k"} {
		e.f.tap(testUser, testChat, msgID(t, m1), "hb:abcdef:"+c)
	}
	var out Outcome
	select {
	case out = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("wait did not end")
	}
	if out.Resolved != state.ResolvedPhone || out.Answer == nil || out.Answer.Choice != ChoiceComplete || out.Flow == nil {
		t.Fatalf("outcome: %+v", out)
	}
	if got := out.Flow.Answers; len(got) != 2 || got[0] != "B" || got[1] != "A, C" {
		t.Errorf("answers: %q", got)
	}
	if e.f.count("sendMessage") != 2 {
		t.Errorf("sent %d messages", e.f.count("sendMessage"))
	}
	eventually(t, "step 1 edit", func() bool { return len(e.f.editsOf(msgID(t, m1))) > 0 })
	if ed := e.f.editsOf(msgID(t, m1)); len(ed) == 0 || !strings.Contains(ed[len(ed)-1], "✅ A, C") {
		t.Errorf("step 1 edits: %v", ed)
	}
	if p := e.pending(t, "abcdef"); p.HasText() || p.Resolved != state.ResolvedPhone {
		t.Errorf("state: %+v", p)
	}
}

func TestFlowCompleteResolvesPhone(t *testing.T) {
	e := newEnv(t)
	ch := e.flowChan("abcdef")
	r := addFlow(t, e.store, "abcdef", twoQ(), time.Hour, ch)
	m0 := postedOf(t, e.store, "abcdef", 0, "telegram")
	cb := func(msg int64, data string) telegram.Callback {
		return telegram.Callback{ID: "x", FromID: testUser, ChatID: testChat, MessageID: msg, HasMessage: true, Data: data}
	}
	if !e.disp.Handle(context.Background(), cb(msgID(t, m0), "hb:abcdef:0o0")) {
		t.Fatal("step 0 refused")
	}
	// Step 1 has not been posted yet: its message id is unknown, so post it as advance would.
	w := flowWaiter(e.store, e.dir, e.log, r, ch)
	w.advance(context.Background())
	m1 := postedOf(t, e.store, "abcdef", 1, "telegram")
	for _, c := range []string{"1t1", "1t0", "1k"} {
		if got := e.disp.Handle(context.Background(), cb(msgID(t, m1), "hb:abcdef:"+c)); got != (c == "1k") {
			t.Fatalf("%s: answered = %v", c, got)
		}
	}
	if ts := e.f.toasts(); len(ts) != 4 || ts[0] != "Answer sent" || ts[1] != "" || ts[3] != "✅ Sent" {
		t.Errorf("toasts: %q", ts)
	}
	out := w.Wait(context.Background())
	if out.Resolved != state.ResolvedPhone || out.Answer == nil || out.Answer.Choice != ChoiceComplete || out.Answer.By != testUser {
		t.Fatalf("outcome: %+v", out)
	}
	if out.Flow == nil || len(out.Flow.Answers) != 2 || out.Flow.Answers[0] != "A" || out.Flow.Answers[1] != "A, B" {
		t.Fatalf("flow: %+v", out.Flow)
	}
}

func TestFlowToggleRefreshKeyboard(t *testing.T) {
	e := newEnv(t)
	f := twoQ()
	f.Questions = f.Questions[1:]
	ch := e.flowChan("abcdef")
	addFlow(t, e.store, "abcdef", f, time.Hour, ch)
	m0 := postedOf(t, e.store, "abcdef", 0, "telegram")
	if e.disp.Handle(context.Background(), telegram.Callback{ID: "x", FromID: testUser, ChatID: testChat,
		MessageID: msgID(t, m0), HasMessage: true, Data: "hb:abcdef:0t1"}) {
		t.Error("a toggle reported as an answer")
	}
	ed := e.f.last("editMessageText")
	if ed == nil {
		t.Fatal("no refresh")
	}
	kb := marshalOf(ed["reply_markup"])
	if !strings.Contains(kb, "☑ B") || !strings.Contains(kb, "☐ A") || !strings.Contains(kb, "hb:abcdef:0k") {
		t.Errorf("keyboard: %s", kb)
	}
	if ed["text"] != m0.Text {
		t.Errorf("text changed on refresh: %v", ed["text"])
	}
	if p := e.pending(t, "abcdef"); len(p.Flow.Picks) != 1 || p.Flow.Picks[0] != 1 || p.Answer != nil {
		t.Errorf("flow: %+v", p.Flow)
	}
}

func TestFlowEscapesAnswerEcho(t *testing.T) {
	e := newEnv(t)
	f := qflow.Flow{Questions: []qflow.Question{{Text: "Q?", Labels: []string{"a<b & c", "x"}, Descs: []string{"", ""}}}}
	ch := e.flowChan("abcdef")
	addFlow(t, e.store, "abcdef", f, time.Hour, ch)
	m0 := postedOf(t, e.store, "abcdef", 0, "telegram")
	if !e.disp.Handle(context.Background(), telegram.Callback{ID: "x", FromID: testUser, ChatID: testChat,
		MessageID: msgID(t, m0), HasMessage: true, Data: "hb:abcdef:0o0"}) {
		t.Fatal("refused")
	}
	ed := e.f.last("editMessageText")
	if ed == nil || !strings.Contains(ed["text"].(string), "✅ a&lt;b &amp; c") {
		t.Errorf("edit: %v", ed)
	}
	if p := e.pending(t, "abcdef"); p.Flow.Answers[0] != "a<b & c" || p.Answer == nil || p.Answer.Choice != ChoiceComplete {
		t.Errorf("state: %+v", p)
	}
	if toasts := e.f.toasts(); len(toasts) != 1 || toasts[0] != "✅ Sent" {
		t.Errorf("toasts: %v", toasts)
	}
}

func TestFlowTapChecks(t *testing.T) {
	e := newEnv(t)
	ch := e.flowChan("abcdef")
	addFlow(t, e.store, "abcdef", twoQ(), time.Hour, ch)
	m0 := postedOf(t, e.store, "abcdef", 0, "telegram")
	cb := func(from, msg int64, data string) telegram.Callback {
		return telegram.Callback{ID: "x", FromID: from, ChatID: testChat, MessageID: msg, HasMessage: true, Data: data}
	}
	for _, tc := range []struct {
		name string
		cb   telegram.Callback
		want string
	}{
		{"other message", cb(testUser, 999, "hb:abcdef:0o0"), toastExpired},
		{"stranger", cb(77, msgID(t, m0), "hb:abcdef:0o0"), toastDenied},
		{"legacy choice", cb(testUser, msgID(t, m0), "hb:abcdef:o0"), toastExpired},
		{"step mismatch", cb(testUser, msgID(t, m0), "hb:abcdef:1o0"), toastInvalid},
		{"toggle on single", cb(testUser, msgID(t, m0), "hb:abcdef:0t0"), toastInvalid},
		{"option out of range", cb(testUser, msgID(t, m0), "hb:abcdef:0o5"), toastInvalid},
	} {
		if e.disp.Handle(context.Background(), tc.cb) {
			t.Errorf("%s: accepted", tc.name)
		}
		if ts := e.f.toasts(); ts[len(ts)-1] != tc.want {
			t.Errorf("%s: toast %q, want %q", tc.name, ts[len(ts)-1], tc.want)
		}
	}
	if p := e.pending(t, "abcdef"); p.Flow.Step != 0 || len(p.Flow.Answers) != 0 || p.Answer != nil {
		t.Errorf("state changed: %+v", p.Flow)
	}
	if e.f.count("editMessageText") != 0 {
		t.Error("message edited for a refused tap")
	}
	if !e.disp.Handle(context.Background(), cb(testUser, msgID(t, m0), "hb:abcdef:0o2")) {
		t.Fatal("valid tap refused")
	}
	if e.disp.Handle(context.Background(), cb(testUser, msgID(t, m0), "hb:abcdef:0o1")) {
		t.Error("second tap on an answered step accepted")
	}
	if ts := e.f.toasts(); ts[len(ts)-1] != toastAnswered {
		t.Errorf("toasts: %v", ts)
	}
}

// flowTerminalOrTimeout answers Q1 on Telegram, waits for Q2, then ends the
// call with end and checks that only Q2's message is closed with line.
func flowTerminalOrTimeout(t *testing.T, ttl time.Duration, end func(e *env), line, resolved string) {
	e := newEnv(t)
	ch := e.flowChan("abcdef")
	r := addFlow(t, e.store, "abcdef", twoQ(), ttl, ch)
	m0 := postedOf(t, e.store, "abcdef", 0, "telegram")
	e.f.tap(testUser, testChat, msgID(t, m0), "hb:abcdef:0o1")
	done := runWait(flowWaiter(e.store, e.dir, e.log, r, ch), context.Background())
	eventually(t, "question 2", func() bool { return e.f.count("sendMessage") == 2 })
	eventually(t, "posted step", func() bool { p := e.pending(t, "abcdef"); return p.Flow != nil && p.Flow.PostedStep == 1 })
	m1 := postedOf(t, e.store, "abcdef", 1, "telegram")
	eventually(t, "step 0 edit", func() bool { return len(e.f.editsOf(msgID(t, m0))) == 1 })
	end(e)
	var out Outcome
	select {
	case out = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("wait did not end")
	}
	if out.Resolved != resolved || out.Answer != nil {
		t.Fatalf("outcome: %+v", out)
	}
	if ed := e.f.editsOf(msgID(t, m0)); len(ed) != 1 || !strings.Contains(ed[0], "✅ B") {
		t.Errorf("closed Q1 message edited again: %v", ed)
	}
	ed := e.f.editsOf(msgID(t, m1))
	if len(ed) != 1 || !strings.Contains(ed[0], line) || !strings.Contains(ed[0], "Second question?") {
		t.Errorf("Q2 edits: %v", ed)
	}
	p := e.pending(t, "abcdef")
	if p.Answer != nil || p.Resolved != resolved || p.HasText() {
		t.Errorf("state: %+v", p)
	}
}

func TestFlowTerminalDiscards(t *testing.T) {
	flowTerminalOrTimeout(t, time.Hour, func(e *env) {
		err := e.store.Update(func(s *state.State) error {
			if _, ok := MarkTerminal(s, "sess-abcdef", ToolAskUserQuestion, "", time.Now()); !ok {
				t.Error("nothing to mark")
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}, LineTerminal, state.ResolvedTerminal)
}

func TestFlowTimeoutDiscards(t *testing.T) {
	flowTerminalOrTimeout(t, 1500*time.Millisecond, func(*env) {}, LineExpired, state.ResolvedExpired)
}

func TestFlowNotLeaderStillAdvances(t *testing.T) {
	e := newEnv(t)
	ch := e.flowChan("abcdef")
	r := addFlow(t, e.store, "abcdef", twoQ(), time.Hour, ch)
	// Another process holds the poller lock: this waiter never leads.
	other := state.NewLock(filepath.Join(e.dir, PollerLockName))
	if ok, err := other.TryLock(); !ok || err != nil {
		t.Skip("cannot hold the lock in this process")
	}
	defer func() { _ = other.Unlock() }()
	m0 := postedOf(t, e.store, "abcdef", 0, "telegram")
	if !e.disp.Handle(context.Background(), telegram.Callback{ID: "x", FromID: testUser, ChatID: testChat,
		MessageID: msgID(t, m0), HasMessage: true, Data: "hb:abcdef:0o0"}) {
		t.Fatal("refused")
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := runWait(flowWaiter(e.store, e.dir, e.log, r, ch), ctx)
	eventually(t, "question 2", func() bool { return e.f.count("sendMessage") == 2 })
	cancel()
	<-done
}

func TestFlowPhoneAnswerWithoutCompleteFlowClosesAsTerminal(t *testing.T) {
	e := newEnv(t)
	ch := e.flowChan("abcdef")
	r := addFlow(t, e.store, "abcdef", twoQ(), time.Hour, ch)
	m0 := postedOf(t, e.store, "abcdef", 0, "telegram")
	// An answer that does not come with a completed flow (written by hand).
	if err := e.store.Update(func(s *state.State) error {
		p := s.Pending["abcdef"]
		p.Answer = &state.Answer{Choice: ChoiceComplete, By: testUser, At: time.Now(), Channel: state.ChannelTelegram}
		s.Pending["abcdef"] = p
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	out := flowWaiter(e.store, e.dir, e.log, r, ch).Wait(context.Background())
	if out.Resolved != state.ResolvedPhone || out.Flow == nil || out.Flow.Complete() {
		t.Fatalf("outcome: %+v", out)
	}
	if ed := e.f.editsOf(msgID(t, m0)); len(ed) != 1 || !strings.Contains(ed[0], LineTerminal) {
		t.Errorf("edits: %v", ed)
	}
}

// --- typed answers (Telegram) ---

// reply queues a text message replying to message replyTo.
func (f *fakeTG) reply(from, chat, replyTo int64, text string) int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	id := int64(len(f.updates) + 1)
	m := map[string]any{"message_id": 5000 + id, "text": text, "from": map[string]any{"id": from}, "chat": map[string]any{"id": chat}}
	if replyTo != 0 {
		m["reply_to_message"] = map[string]any{"message_id": replyTo}
	}
	u, _ := json.Marshal(map[string]any{"update_id": id, "message": m})
	f.updates = append(f.updates, u)
	return id
}

func promptID(t *testing.T, e *env, id string, step int) int64 {
	t.Helper()
	for _, m := range e.pending(t, id).Flow.Posted {
		if m.Prompt && m.Step == step {
			n, _ := strconv.ParseInt(m.MessageID, 10, 64)
			return n
		}
	}
	t.Fatalf("no prompt recorded for step %d", step)
	return 0
}

func tapOther(t *testing.T, e *env, m qflow.PostedMsg) {
	t.Helper()
	e.disp.Handle(context.Background(), telegram.Callback{ID: "x", FromID: testUser, ChatID: testChat,
		MessageID: msgID(t, m), HasMessage: true, Data: "hb:abcdef:" + strconv.Itoa(m.Step) + "x"})
}

// typedSetup posts step 0 of f, taps Other on it and returns the prompt's id.
func typedSetup(t *testing.T, e *env, f qflow.Flow) (m0 qflow.PostedMsg, prompt int64) {
	t.Helper()
	addFlow(t, e.store, "abcdef", f, time.Hour, e.flowChan("abcdef"))
	m0 = postedOf(t, e.store, "abcdef", 0, "telegram")
	tapOther(t, e, m0)
	return m0, promptID(t, e, "abcdef", 0)
}

func oneQ() qflow.Flow {
	f := twoQ()
	f.Questions = f.Questions[:1]
	return f
}

func textMsg(from, chat, replyTo int64, text string) telegram.ReplyMessage {
	return telegram.ReplyMessage{FromID: from, ChatID: chat, MessageID: 7, ReplyTo: replyTo, Text: text}
}

func TestTypedAnswerTelegram(t *testing.T) {
	e := newEnv(t)
	m0, prompt := typedSetup(t, e, oneQ())
	sent := e.f.last("sendMessage")
	rm, _ := sent["reply_markup"].(map[string]any)
	if sent["text"] != "✍️ Type your answer to question 1/1 as a reply to this message." || rm["force_reply"] != true {
		t.Errorf("prompt: %v", sent)
	}
	if !e.disp.HandleText(context.Background(), textMsg(testUser, testChat, prompt, "Use Redis")) {
		t.Fatal("reply refused")
	}
	p := e.pending(t, "abcdef")
	if len(p.Flow.Answers) != 1 || p.Flow.Answers[0] != "Use Redis" || p.Answer == nil || p.Answer.Choice != ChoiceComplete {
		t.Errorf("state: %+v", p)
	}
	if ed := e.f.editsOf(msgID(t, m0)); len(ed) == 0 || !strings.Contains(ed[len(ed)-1], "✅ Use Redis (from phone") {
		t.Errorf("edits: %v", ed)
	}
}

func TestTypedAnswerViaLeader(t *testing.T) {
	e := newEnv(t)
	ch := e.flowChan("abcdef")
	r := addFlow(t, e.store, "abcdef", oneQ(), time.Hour, ch)
	m0 := postedOf(t, e.store, "abcdef", 0, "telegram")
	e.f.tap(testUser, testChat, msgID(t, m0), "hb:abcdef:0x")
	done := runWait(flowWaiter(e.store, e.dir, e.log, r, ch), context.Background())
	eventually(t, "prompt", func() bool { return e.f.count("sendMessage") == 2 })
	eventually(t, "prompt recorded", func() bool {
		for _, m := range e.pending(t, "abcdef").Flow.Posted {
			if m.Prompt {
				return true
			}
		}
		return false
	})
	e.f.reply(testUser, testChat, 0, "not a reply")
	e.f.reply(testUser, testChat, promptID(t, e, "abcdef", 0), "typed")
	select {
	case out := <-done:
		if out.Flow == nil || len(out.Flow.Answers) != 1 || out.Flow.Answers[0] != "typed" {
			t.Fatalf("outcome: %+v", out)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("wait did not end")
	}
}

func TestTypedAnswerRejected(t *testing.T) {
	e := newEnv(t)
	_, prompt := typedSetup(t, e, oneQ())
	ctx := context.Background()
	sends := e.f.count("sendMessage")
	if e.disp.HandleText(ctx, textMsg(77, testChat, prompt, "evil")) || e.disp.HandleText(ctx, textMsg(testUser, 99, prompt, "evil")) {
		t.Fatal("stranger accepted")
	}
	if e.f.count("sendMessage") != sends || len(e.pending(t, "abcdef").Flow.Answers) != 0 {
		t.Error("stranger changed something")
	}
	if e.disp.HandleText(ctx, textMsg(testUser, testChat, prompt, "a\u202eb")) {
		t.Fatal("U+202E accepted")
	}
	if got := e.f.sentTexts(); len(got) != sends+1 || !strings.HasPrefix(got[sends], "⚠️ Not accepted: ") || !strings.HasSuffix(got[sends], ". Reply to the prompt again.") {
		t.Errorf("refusal: %q", got)
	}
	if e.disp.HandleText(ctx, textMsg(testUser, testChat, prompt, strings.Repeat("x", 2001))) {
		t.Fatal("2001 runes accepted")
	}
	if e.disp.HandleText(ctx, textMsg(testUser, testChat, prompt, "   ")) {
		t.Fatal("blank accepted")
	}
	if e.f.count("sendMessage") != sends+3 {
		t.Errorf("sends %d", e.f.count("sendMessage"))
	}
	if p := e.pending(t, "abcdef"); len(p.Flow.Answers) != 0 || !p.Flow.Typing || p.Answer != nil {
		t.Errorf("state changed: %+v", p)
	}
	if !e.disp.HandleText(ctx, textMsg(testUser, testChat, prompt, strings.Repeat("é", 2000))) {
		t.Fatal("retry (2000 runes) refused")
	}
}

func TestTypedReplyToNonPrompt(t *testing.T) {
	e := newEnv(t)
	m0, _ := typedSetup(t, e, oneQ())
	sends := e.f.count("sendMessage")
	if e.disp.HandleText(context.Background(), textMsg(testUser, testChat, msgID(t, m0), "hi")) ||
		e.disp.HandleText(context.Background(), textMsg(testUser, testChat, 0, "hi")) {
		t.Fatal("accepted")
	}
	if e.f.count("sendMessage") != sends || len(e.pending(t, "abcdef").Flow.Answers) != 0 {
		t.Error("something changed")
	}
}

func TestTypedReplyToOldPrompt(t *testing.T) {
	e := newEnv(t)
	ch := e.flowChan("abcdef")
	r := addFlow(t, e.store, "abcdef", twoQ(), time.Hour, ch)
	m0 := postedOf(t, e.store, "abcdef", 0, "telegram")
	tapOther(t, e, m0)
	old := promptID(t, e, "abcdef", 0)
	// The user picks an option instead, moving on to step 1, which is then typing.
	e.disp.Handle(context.Background(), telegram.Callback{ID: "x", FromID: testUser, ChatID: testChat,
		MessageID: msgID(t, m0), HasMessage: true, Data: "hb:abcdef:0o0"})
	flowWaiter(e.store, e.dir, e.log, r, ch).advance(context.Background())
	tapOther(t, e, postedOf(t, e.store, "abcdef", 1, "telegram"))
	promptID(t, e, "abcdef", 1)
	sends := e.f.count("sendMessage")
	if e.disp.HandleText(context.Background(), textMsg(testUser, testChat, old, "late")) {
		t.Fatal("old prompt accepted")
	}
	p := e.pending(t, "abcdef")
	if e.f.count("sendMessage") != sends || len(p.Flow.Answers) != 1 || p.Flow.Step != 1 || !p.Flow.Typing {
		t.Errorf("state: %+v", p.Flow)
	}
}

func TestTypedAnswerEscaped(t *testing.T) {
	e := newEnv(t)
	m0, prompt := typedSetup(t, e, oneQ())
	if !e.disp.HandleText(context.Background(), textMsg(testUser, testChat, prompt, "a<b & c")) {
		t.Fatal("refused")
	}
	if p := e.pending(t, "abcdef"); p.Flow.Answers[0] != "a<b & c" {
		t.Errorf("answers: %q", p.Flow.Answers)
	}
	if ed := e.f.editsOf(msgID(t, m0)); len(ed) == 0 || !strings.Contains(ed[len(ed)-1], "a&lt;b &amp; c") {
		t.Errorf("edits: %v", ed)
	}
}

func TestTypedAnswerProcessAllowed(t *testing.T) {
	e := newEnv(t)
	_, prompt := typedSetup(t, e, oneQ())
	// Allowed by the request, but not by this process's configuration.
	e.disp.Allowed = []int64{999}
	sends := e.f.count("sendMessage")
	if e.disp.HandleText(context.Background(), textMsg(testUser, testChat, prompt, "hi")) || e.f.count("sendMessage") != sends ||
		len(e.pending(t, "abcdef").Flow.Answers) != 0 {
		t.Error("user outside d.Allowed was handled")
	}
}

func TestTypedNoRefusalForStalePrompt(t *testing.T) {
	e := newEnv(t)
	ch := e.flowChan("abcdef")
	r := addFlow(t, e.store, "abcdef", twoQ(), time.Hour, ch)
	m0 := postedOf(t, e.store, "abcdef", 0, "telegram")
	tapOther(t, e, m0)
	old := promptID(t, e, "abcdef", 0)
	e.disp.Handle(context.Background(), telegram.Callback{ID: "x", FromID: testUser, ChatID: testChat,
		MessageID: msgID(t, m0), HasMessage: true, Data: "hb:abcdef:0o0"})
	flowWaiter(e.store, e.dir, e.log, r, ch).advance(context.Background())
	sends := e.f.count("sendMessage")
	if e.disp.HandleText(context.Background(), textMsg(testUser, testChat, old, "a\u202eb")) || e.f.count("sendMessage") != sends {
		t.Error("refusal for a stale prompt")
	}
}

func TestTypedNoRefusalAfterTypingMovedToSlack(t *testing.T) {
	e := newEnv(t)
	_, prompt := typedSetup(t, e, oneQ())
	if err := e.store.Update(func(s *state.State) error {
		r := s.Pending["abcdef"]
		f := r.Flow.Clone()
		f.TypingVia = state.ChannelSlack
		r.Flow = &f
		s.Pending["abcdef"] = r
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	sends := e.f.count("sendMessage")
	if e.disp.HandleText(context.Background(), textMsg(testUser, testChat, prompt, "a\u202eb")) || e.f.count("sendMessage") != sends {
		t.Error("refusal although typing moved to Slack")
	}
	if e.disp.HandleText(context.Background(), textMsg(testUser, testChat, prompt, "fine")) || len(e.pending(t, "abcdef").Flow.Answers) != 0 {
		t.Error("accepted although typing moved to Slack")
	}
}

func TestTypedLongAnswerEchoBounded(t *testing.T) {
	e := newEnv(t)
	m0, prompt := typedSetup(t, e, oneQ())
	long := strings.Repeat("x", 2000)
	if !e.disp.HandleText(context.Background(), textMsg(testUser, testChat, prompt, long)) {
		t.Fatal("refused")
	}
	if p := e.pending(t, "abcdef"); p.Flow.Answers[0] != long {
		t.Error("stored answer was shortened")
	}
	ed := e.f.editsOf(msgID(t, m0))
	if len(ed) == 0 || strings.Contains(ed[len(ed)-1], strings.Repeat("x", 400)) || !strings.Contains(ed[len(ed)-1], "…") {
		t.Errorf("edit not bounded: %d", len(ed))
	}
}

func TestLeadDispatchesInUpdateOrder(t *testing.T) {
	e := newEnv(t)
	ch := e.flowChan("abcdef")
	r := addFlow(t, e.store, "abcdef", oneQ(), time.Hour, ch)
	m0 := postedOf(t, e.store, "abcdef", 0, "telegram")
	tapOther(t, e, m0)
	prompt := promptID(t, e, "abcdef", 0)
	// One batch: the typed reply, then a tap on option A. The reply wins.
	e.f.reply(testUser, testChat, prompt, "typed first")
	e.f.tap(testUser, testChat, msgID(t, m0), "hb:abcdef:0o0")
	out := runWait(flowWaiter(e.store, e.dir, e.log, r, ch), context.Background())
	select {
	case o := <-out:
		if o.Flow == nil || o.Flow.Answers[0] != "typed first" {
			t.Fatalf("outcome: %+v", o.Flow)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("wait did not end")
	}
}
