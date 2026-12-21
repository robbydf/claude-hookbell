package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/robbydf/claude-hookbell/internal/config"
	"github.com/robbydf/claude-hookbell/internal/idle"
	"github.com/robbydf/claude-hookbell/internal/logx"
	"github.com/robbydf/claude-hookbell/internal/reply"
	"github.com/robbydf/claude-hookbell/internal/state"
)

// replyTG is a fake Telegram Bot API for the respond hook: it records every
// call and serves queued callback_query updates from getUpdates.
type replyTG struct {
	srv *httptest.Server

	mu      sync.Mutex
	nextMsg int64
	sent    []map[string]any
	edits   []map[string]any
	toasts  []string
	updates []json.RawMessage
	// autoTap, when set, answers every sendMessage that has buttons: it gets
	// the callback_data values and returns the one to tap ("" = no tap).
	autoTap func(data []string) string
	// autoTaps is autoTap for several taps on one message, in order.
	autoTaps func(data []string) []string
	// rejectLong makes the next N sendMessage calls fail with Telegram's
	// "message is too long" 400.
	rejectLong int
}

func newReplyTG(t *testing.T) *replyTG {
	t.Helper()
	f := &replyTG{nextMsg: 100}
	f.srv = httptest.NewServer(http.HandlerFunc(f.handle))
	t.Cleanup(f.srv.Close)
	t.Setenv("HOOKBELL_TELEGRAM_API_URL", f.srv.URL)
	return f
}

func (f *replyTG) handle(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	var body map[string]any
	_ = json.Unmarshal(b, &body)
	f.mu.Lock()
	defer f.mu.Unlock()
	switch r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:] {
	case "sendMessage":
		if f.rejectLong > 0 {
			f.rejectLong--
			f.sent = append(f.sent, body)
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"ok":false,"error_code":400,"description":"Bad Request: message is too long"}`)
			return
		}
		f.nextMsg++
		f.sent = append(f.sent, body)
		if f.autoTap != nil {
			if data := f.buttons(body); len(data) > 0 {
				if pick := f.autoTap(data); pick != "" {
					f.queueTap(42, 42, f.nextMsg, pick)
				}
			}
		}
		if f.autoTaps != nil {
			if data := f.buttons(body); len(data) > 0 {
				picks, msg := f.autoTaps(data), f.nextMsg
				// Tap like a person would: once the message is on record.
				go func() {
					waitPosted("telegram", strconv.FormatInt(msg, 10))
					f.mu.Lock()
					defer f.mu.Unlock()
					for _, pick := range picks {
						f.queueTap(42, 42, msg, pick)
					}
				}()
			}
		}
		_, _ = io.WriteString(w, `{"ok":true,"result":{"message_id":`+strconv.FormatInt(f.nextMsg, 10)+`,"chat":{"id":42}}}`)
	case "getUpdates":
		off, _ := body["offset"].(float64)
		var out []json.RawMessage
		for i, u := range f.updates {
			if int64(i+1) >= int64(off) {
				out = append(out, u)
			}
		}
		res, _ := json.Marshal(out)
		_, _ = io.WriteString(w, `{"ok":true,"result":`+string(res)+`}`)
	case "answerCallbackQuery":
		f.toasts = append(f.toasts, body["text"].(string))
		_, _ = io.WriteString(w, `{"ok":true,"result":true}`)
	case "editMessageText":
		f.edits = append(f.edits, body)
		_, _ = io.WriteString(w, `{"ok":true,"result":true}`)
	default:
		_, _ = io.WriteString(w, `{"ok":true,"result":{}}`)
	}
}

func (f *replyTG) buttons(body map[string]any) []string {
	var out []string
	rm, _ := body["reply_markup"].(map[string]any)
	rows, _ := rm["inline_keyboard"].([]any)
	for _, row := range rows {
		for _, b := range row.([]any) {
			out = append(out, b.(map[string]any)["callback_data"].(string))
		}
	}
	return out
}

func (f *replyTG) queueTap(user, chat, msg int64, data string) {
	id := int64(len(f.updates) + 1)
	u, _ := json.Marshal(map[string]any{"update_id": id, "callback_query": map[string]any{
		"id": "cb" + strconv.FormatInt(id, 10), "data": data, "from": map[string]any{"id": user},
		"message": map[string]any{"message_id": msg, "chat": map[string]any{"id": chat}},
	}})
	f.updates = append(f.updates, u)
}

func (f *replyTG) sentCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.sent)
}

func (f *replyTG) editTexts() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, e := range f.edits {
		out = append(out, e["text"].(string))
	}
	return out
}

func (f *replyTG) waitSent(t *testing.T, n int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for f.sentCount() < n {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %d sent messages", n)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func fastReplies(t *testing.T) {
	t.Helper()
	old := replyTiming
	replyTiming = reply.Timing{Tick: 10 * time.Millisecond, PollTimeout: 1, PollGap: 5 * time.Millisecond,
		ErrBackoff: 10 * time.Millisecond, ConflictBackoff: 10 * time.Millisecond, SocketBackoff: 10 * time.Millisecond}
	t.Cleanup(func() { replyTiming = old })
}

const repliesOn = "[replies]\nenabled = true\n"

// respondRun runs `hookbell hook respond` with stdin and returns exit code and stdout.
func respondRun(t *testing.T, stdin string) (int, string) {
	t.Helper()
	return hook(t, "respond", stdin)
}

func permReq(tool, input string) string {
	return `{"session_id":"sess-1","cwd":"/tmp/proj","hook_event_name":"PermissionRequest","tool_name":"` + tool + `","tool_input":` + input + `}`
}

const bashReq = `{"command":"rm -rf build"}`

func TestRespondDecisions(t *testing.T) {
	askInput := `{"questions":[{"question":"Tea or coffee?","header":"Drink","options":[{"label":"Tea","description":"hot"},{"label":"Coffee","description":"black"}],"multiSelect":false}],"metadata":{"source":"x"}}`
	planInput := `{"plan":"Step 1","planFilePath":"/p/plan.md"}`
	tests := []struct {
		name   string
		tool   string
		input  string
		choice string
		check  func(t *testing.T, d map[string]any)
		edit   string
	}{
		{"permission allow", "Bash", bashReq, "a", func(t *testing.T, d map[string]any) {
			if d["behavior"] != "allow" || d["updatedInput"] != nil {
				t.Errorf("%v", d)
			}
		}, "Allowed from phone"},
		{"permission deny", "Bash", bashReq, "d", func(t *testing.T, d map[string]any) {
			if d["behavior"] != "deny" || d["message"] != "Denied from phone via hookbell." {
				t.Errorf("%v", d)
			}
		}, "Denied from phone"},
		{"question", "AskUserQuestion", askInput, "0o1", func(t *testing.T, d map[string]any) {
			ui, _ := d["updatedInput"].(map[string]any)
			ans, _ := ui["answers"].(map[string]any)
			if d["behavior"] != "allow" || ans["Tea or coffee?"] != "Coffee" || ui["metadata"] == nil || ui["questions"] == nil {
				t.Errorf("%v", d)
			}
		}, "✅ Coffee (from phone"},
		{"plan approve", "ExitPlanMode", planInput, "a", func(t *testing.T, d map[string]any) {
			ui, _ := d["updatedInput"].(map[string]any)
			perms, _ := d["updatedPermissions"].([]any)
			if d["behavior"] != "allow" || ui["plan"] != "Step 1" || ui["planFilePath"] != "/p/plan.md" || len(perms) != 1 {
				t.Errorf("%v", d)
			}
		}, "Plan approved from phone"},
		{"plan keep planning", "ExitPlanMode", planInput, "d", func(t *testing.T, d map[string]any) {
			if d["behavior"] != "deny" || !strings.Contains(d["message"].(string), "keep planning") {
				t.Errorf("%v", d)
			}
		}, "Keep planning"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := setup(t, repliesOn)
			tg := newReplyTG(t)
			fastReplies(t)
			tg.autoTap = func(data []string) string {
				for _, d := range data {
					if strings.HasSuffix(d, ":"+tc.choice) {
						return d
					}
				}
				t.Errorf("no %q button in %v", tc.choice, data)
				return ""
			}
			code, out := respondRun(t, permReq(tc.tool, tc.input))
			if code != 0 {
				t.Fatalf("exit %d", code)
			}
			var m map[string]any
			if err := json.Unmarshal([]byte(out), &m); err != nil {
				t.Fatalf("stdout is not JSON: %q", out)
			}
			hso := m["hookSpecificOutput"].(map[string]any)
			if hso["hookEventName"] != "PermissionRequest" {
				t.Errorf("%v", hso)
			}
			tc.check(t, hso["decision"].(map[string]any))
			if edits := tg.editTexts(); len(edits) != 1 || !strings.Contains(edits[0], tc.edit) {
				t.Errorf("edits: %v", edits)
			}
			// Slack gets a plain alert without any keyboard.
			if len(f.slack) != 1 || strings.Contains(f.slack[0], "callback_data") {
				t.Errorf("slack: %v", f.slack)
			}
			st, _ := state.OpenDefault().Read()
			for _, p := range st.Pending {
				if p.Resolved != state.ResolvedPhone || p.Text != "" {
					t.Errorf("pending: %+v", p)
				}
			}
			if len(st.Messages) != 2 {
				t.Errorf("message refs: %+v", st.Messages)
			}
		})
	}
}

func TestRespondMessageContent(t *testing.T) {
	setup(t, repliesOn)
	tg := newReplyTG(t)
	fastReplies(t)
	tg.autoTap = func(d []string) string { return d[0] }
	respondRun(t, permReq("Bash", bashReq))
	body := tg.sent[0]
	text := body["text"].(string)
	if !strings.Contains(text, "🔐 Permission") || !strings.Contains(text, "permission to use Bash") || !strings.Contains(text, "rm -rf build") {
		t.Errorf("text: %s", text)
	}
	if strings.Contains(text, "sess-1") {
		t.Error("session id leaked")
	}
	rows := body["reply_markup"].(map[string]any)["inline_keyboard"].([]any)
	if len(rows) != 1 || len(rows[0].([]any)) != 2 {
		t.Fatalf("keyboard: %v", rows)
	}
	for _, b := range rows[0].([]any) {
		if d := b.(map[string]any)["callback_data"].(string); len(d) > 64 || !strings.HasPrefix(d, "hb:") {
			t.Errorf("callback_data %q", d)
		}
	}
}

func TestRespondQuestionButtonsOnePerRowTruncated(t *testing.T) {
	setup(t, repliesOn)
	tg := newReplyTG(t)
	fastReplies(t)
	long := strings.Repeat("x", 60)
	tg.autoTap = func(d []string) string { return d[0] }
	in := `{"questions":[{"question":"Pick?","options":[{"label":"` + long + `"},{"label":"B"},{"label":"C"}],"multiSelect":false}]}`
	_, out := respondRun(t, permReq("AskUserQuestion", in))
	if !strings.Contains(out, long) { // the answer carries the full label
		t.Errorf("full label missing from answer: %s", out)
	}
	rows := tg.sent[0]["reply_markup"].(map[string]any)["inline_keyboard"].([]any)
	if len(rows) != 4 { // three options, then Other
		t.Fatalf("rows = %d", len(rows))
	}
	first := rows[0].([]any)[0].(map[string]any)["text"].(string)
	if n := len([]rune(first)); n != 40 || !strings.HasSuffix(first, "…") {
		t.Errorf("button label %q (%d runes)", first, n)
	}
	text := tg.sent[0]["text"].(string)
	if !strings.Contains(text, "Pick?") {
		t.Errorf("question text missing: %s", text)
	}
}

func TestRespondQuestionNotAnswerable(t *testing.T) {
	q := func(text string) string { return `{"question":"` + text + `","options":[{"label":"x"}]}` }
	five := `{"questions":[` + strings.Join([]string{q("A?"), q("B?"), q("C?"), q("D?"), q("E?")}, ",") + `]}`
	same := `{"questions":[` + q("A?") + `,` + q("A?") + `]}`
	single := `{"questions":[{"question":"A?","options":[{"label":"x"}],"multiSelect":false}]}`
	tests := []struct {
		name, level, input string
	}{
		{"five questions", "full", five},
		{"repeated question", "full", same},
		{"minimal level", "minimal", single},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := setup(t, repliesOn)
			t.Setenv("HOOKBELL_TELEGRAM_CONTENT_LEVEL", tc.level)
			tg := newReplyTG(t)
			fastReplies(t)
			start := time.Now()
			code, out := respondRun(t, permReq("AskUserQuestion", tc.input))
			if code != 0 || out != "" {
				t.Fatalf("code=%d stdout=%q", code, out)
			}
			if time.Since(start) > 3*time.Second {
				t.Error("must not wait")
			}
			if tg.sentCount() != 1 {
				t.Fatalf("sent %d", tg.sentCount())
			}
			body := tg.sent[0]
			if _, has := body["reply_markup"]; has {
				t.Error("buttons on an unanswerable question")
			}
			if !strings.Contains(body["text"].(string), "Answer in the app/terminal") {
				t.Errorf("text: %s", body["text"])
			}
			if len(f.slack) != 1 {
				t.Errorf("slack alert missing")
			}
			st, _ := state.OpenDefault().Read()
			if len(st.Pending) != 0 {
				t.Errorf("pending: %+v", st.Pending)
			}
		})
	}
}

func TestRespondSilentCases(t *testing.T) {
	tests := []struct {
		name  string
		extra string
		env   map[string]string
		idle  time.Duration
	}{
		{name: "replies disabled", extra: ""},
		{name: "telegram disabled", extra: repliesOn, env: map[string]string{"HOOKBELL_TELEGRAM_ENABLED": "false"}},
		{name: "event disabled", extra: repliesOn, env: map[string]string{"HOOKBELL_EVENTS_PERMISSION": "false"}},
		{name: "user active", extra: repliesOn, env: map[string]string{"HOOKBELL_ONLY_WHEN_AWAY": "true", "HOOKBELL_HOLD_WHILE_ACTIVE_TIMEOUT": "0"}, idle: time.Second},
		{name: "group chat without allowed users", extra: repliesOn, env: map[string]string{"HOOKBELL_TELEGRAM_CHAT_ID": "-100123"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := setup(t, tc.extra)
			tg := newReplyTG(t)
			fastReplies(t)
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			if tc.idle > 0 {
				idleDetector = func() idle.Detector { return idle.Fixed(tc.idle, nil) }
			}
			code, out := respondRun(t, permReq("Bash", bashReq))
			if code != 0 || out != "" {
				t.Fatalf("code=%d stdout=%q", code, out)
			}
			if tg.sentCount() != 0 || len(f.slack) != 0 {
				t.Errorf("sent telegram=%d slack=%d", tg.sentCount(), len(f.slack))
			}
		})
	}
}

func TestRespondGroupChatWithAllowedUsersAndWrongTapper(t *testing.T) {
	setup(t, repliesOn)
	t.Setenv("HOOKBELL_TELEGRAM_CHAT_ID", "-100123")
	t.Setenv("HOOKBELL_TELEGRAM_ALLOWED_USER_IDS", "7, 8")
	tg := newReplyTG(t)
	fastReplies(t)
	cfg, _, err := config.LoadLenient()
	if err != nil || !cfg.RepliesActive() {
		t.Fatalf("replies should be active: %v", err)
	}
	cfg.Replies.Timeout = config.Duration(400 * time.Millisecond)
	// A member who is not on the list taps first; then the allowed user does.
	go func() {
		tg.waitSent(t, 1)
		tg.mu.Lock()
		data := tg.buttons(tg.sent[0])[0]
		tg.queueTap(99, -100123, tg.nextMsg, data)
		tg.mu.Unlock()
	}()
	out := respond(context.Background(), cfg, logx.New("", false), strings.NewReader(permReq("Bash", bashReq)))
	if out != nil {
		t.Fatalf("a stranger's tap produced a decision: %s", out)
	}
	tg.mu.Lock()
	defer tg.mu.Unlock()
	if len(tg.toasts) != 1 || tg.toasts[0] != "Not allowed" {
		t.Errorf("toasts: %v", tg.toasts)
	}
}

func TestRespondRateLimited(t *testing.T) {
	setup(t, repliesOn)
	t.Setenv("HOOKBELL_RATE_LIMIT", "1/1h")
	tg := newReplyTG(t)
	fastReplies(t)
	tg.autoTap = func(d []string) string { return d[0] }
	if _, out := respondRun(t, permReq("Bash", bashReq)); out == "" {
		t.Fatal("first request not answered")
	}
	if code, out := respondRun(t, permReq("Bash", `{"command":"other"}`)); code != 0 || out != "" || tg.sentCount() != 1 {
		t.Errorf("second: code=%d out=%q sent=%d", code, out, tg.sentCount())
	}
	// Dedupe does not apply: a repeat of the same request is also sent when the rate allows.
}

func TestRespondNoDedupeForRepeatedRequests(t *testing.T) {
	setup(t, repliesOn)
	tg := newReplyTG(t)
	fastReplies(t)
	tg.autoTap = func(d []string) string { return d[0] }
	for i := 0; i < 2; i++ {
		if _, out := respondRun(t, permReq("Bash", bashReq)); out == "" {
			t.Fatalf("request %d not answered", i)
		}
	}
}

func TestRespondCancelIsTerminal(t *testing.T) {
	setup(t, repliesOn)
	tg := newReplyTG(t)
	fastReplies(t)
	cfg, _, err := config.LoadLenient()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan []byte, 1)
	go func() { done <- respond(ctx, cfg, logx.New("", false), strings.NewReader(permReq("Bash", bashReq))) }()
	tg.waitSent(t, 1)
	cancel() // what a SIGTERM from a local No/Esc does
	select {
	case out := <-done:
		if out != nil {
			t.Fatalf("printed %s", out)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("respond ignored cancellation")
	}
	if edits := tg.editTexts(); len(edits) != 1 || !strings.Contains(edits[0], "Answered in app/terminal") {
		t.Errorf("edits: %v", edits)
	}
	st, _ := state.OpenDefault().Read()
	for _, p := range st.Pending {
		if p.Resolved != state.ResolvedTerminal {
			t.Errorf("pending: %+v", p)
		}
	}
}

func TestRespondTimeoutExpires(t *testing.T) {
	setup(t, repliesOn)
	tg := newReplyTG(t)
	fastReplies(t)
	cfg, _, _ := config.LoadLenient()
	cfg.Replies.Timeout = config.Duration(150 * time.Millisecond)
	out := respond(context.Background(), cfg, logx.New("", false), strings.NewReader(permReq("Bash", bashReq)))
	if out != nil {
		t.Fatalf("a timeout must never allow: %s", out)
	}
	if edits := tg.editTexts(); len(edits) != 1 || !strings.Contains(edits[0], "Timed out") {
		t.Errorf("edits: %v", edits)
	}
}

func TestRespondEndsWhenToolDoneArrives(t *testing.T) {
	setup(t, repliesOn)
	tg := newReplyTG(t)
	fastReplies(t)
	done := make(chan string, 1)
	go func() { _, out := respondRun(t, permReq("Bash", bashReq)); done <- out }()
	tg.waitSent(t, 1)
	// A different command in the same session must not end the wait ...
	postTool := func(input string) string {
		return `{"session_id":"sess-1","hook_event_name":"PostToolUse","tool_name":"Bash","tool_input":` + input + `,"tool_response":{}}`
	}
	if code, out := hook(t, "tool-done", postTool(`{"command":"ls"}`)); code != 0 || out != "" {
		t.Fatalf("tool-done: %d %q", code, out)
	}
	select {
	case <-done:
		t.Fatal("unrelated PostToolUse ended the wait")
	case <-time.After(150 * time.Millisecond):
	}
	// ... the matching one (key order and spacing differ) does.
	if code, out := hook(t, "tool-done", postTool(`{ "command" : "rm -rf build" }`)); code != 0 || out != "" {
		t.Fatalf("tool-done: %d %q", code, out)
	}
	select {
	case out := <-done:
		if out != "" {
			t.Fatalf("printed %q", out)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("respond did not notice tool-done")
	}
	if edits := tg.editTexts(); len(edits) != 1 || !strings.Contains(edits[0], "Answered in app/terminal") {
		t.Errorf("edits: %v", edits)
	}
}

func TestToolDoneFromPostToolUseFailure(t *testing.T) {
	setup(t, repliesOn)
	tg := newReplyTG(t)
	fastReplies(t)
	done := make(chan string, 1)
	go func() { _, out := respondRun(t, permReq("Bash", bashReq)); done <- out }()
	tg.waitSent(t, 1)
	fail := `{"session_id":"sess-1","hook_event_name":"PostToolUseFailure","tool_name":"Bash","tool_input":{"command":"rm -rf build"},"error":"Exit code 2","is_interrupt":false}`
	if code, out := hook(t, "tool-done", fail); code != 0 || out != "" {
		t.Fatalf("tool-done: %d %q", code, out)
	}
	select {
	case out := <-done:
		if out != "" {
			t.Fatalf("printed %q", out)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("respond did not notice the failed tool")
	}
	if edits := tg.editTexts(); len(edits) != 1 || !strings.Contains(edits[0], "Answered in app/terminal") {
		t.Errorf("edits: %v", edits)
	}
}

func TestSessionMovingOnResolvesOpenRequests(t *testing.T) {
	for _, tc := range []struct{ kind, in string }{
		{"finished", `{"session_id":"s","hook_event_name":"Stop","last_assistant_message":"done"}`},
		{"turn-start", `{"session_id":"s","hook_event_name":"UserPromptSubmit","prompt":"next"}`},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			setup(t, repliesOn)
			t.Setenv("HOOKBELL_NO_DETACH", "1")
			err := state.OpenDefault().Update(func(s *state.State) error {
				for id, sess := range map[string]string{"mine01": "s", "other1": "other"} {
					s.Pending[id] = state.PendingRequest{ID: id, SessionID: sess, Tool: "Bash", Created: time.Now(), Expires: time.Now().Add(time.Hour), Text: "t"}
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			hook(t, tc.kind, tc.in)
			st, _ := state.OpenDefault().Read()
			if got := st.Pending["mine01"]; got.Resolved != state.ResolvedTerminal || got.Text != "" {
				t.Errorf("own request: %+v", got)
			}
			if got := st.Pending["other1"]; got.Resolved != "" {
				t.Errorf("other session's request resolved: %+v", got)
			}
		})
	}
}

func TestSessionMovingOnInactiveWithoutReplies(t *testing.T) {
	setup(t, "")
	t.Setenv("HOOKBELL_NO_DETACH", "1")
	_ = state.OpenDefault().Update(func(s *state.State) error {
		s.Pending["mine01"] = state.PendingRequest{ID: "mine01", SessionID: "s", Tool: "Bash", Created: time.Now(), Expires: time.Now().Add(time.Hour)}
		return nil
	})
	hook(t, "turn-start", `{"session_id":"s","hook_event_name":"UserPromptSubmit"}`)
	if st, _ := state.OpenDefault().Read(); st.Pending["mine01"].Resolved != "" {
		t.Error("resolved while replies are off")
	}
}

func TestToolDoneInactiveWithoutReplies(t *testing.T) {
	setup(t, "")
	err := state.OpenDefault().Update(func(s *state.State) error {
		s.Pending["abcdef"] = state.PendingRequest{ID: "abcdef", SessionID: "s", Tool: "AskUserQuestion", Created: time.Now(), Expires: time.Now().Add(time.Hour)}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	hook(t, "tool-done", `{"session_id":"s","hook_event_name":"PostToolUse","tool_name":"AskUserQuestion","tool_input":{}}`)
	st, _ := state.OpenDefault().Read()
	if st.Pending["abcdef"].Resolved != "" {
		t.Error("tool-done acted while replies are off")
	}
}

func TestToolDoneQuestionAndPlanIgnoreInput(t *testing.T) {
	setup(t, repliesOn)
	err := state.OpenDefault().Update(func(s *state.State) error {
		s.Pending["abcdef"] = state.PendingRequest{ID: "abcdef", SessionID: "s", Tool: "ExitPlanMode", InputHash: "x", Created: time.Now(), Expires: time.Now().Add(time.Hour)}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	hook(t, "tool-done", `{"session_id":"s","hook_event_name":"PostToolUse","tool_name":"ExitPlanMode","tool_input":{"plan":"changed"}}`)
	st, _ := state.OpenDefault().Read()
	if st.Pending["abcdef"].Resolved != state.ResolvedTerminal {
		t.Errorf("pending: %+v", st.Pending["abcdef"])
	}
}

func TestLegacyHooksSuppressedWhenRepliesActive(t *testing.T) {
	askPre := `{"session_id":"s","hook_event_name":"PreToolUse","tool_name":"AskUserQuestion","tool_input":{"questions":[{"question":"A?"}]}}`
	planPre := `{"session_id":"s","hook_event_name":"PreToolUse","tool_name":"ExitPlanMode","tool_input":{"plan":"p"}}`
	elicit := `{"session_id":"s","hook_event_name":"Notification","message":"Server asks","notification_type":"elicitation_dialog"}`
	idleIn := `{"session_id":"s","hook_event_name":"Notification","message":"m","notification_type":"idle_prompt"}`
	finished := `{"session_id":"s","hook_event_name":"Stop","last_assistant_message":"done"}`
	tests := []struct {
		name, extra, kind, in string
		env                   map[string]string
		wantSent              bool
		seen                  time.Duration // how long ago respond ran; 0 = a minute ago, <0 = never
	}{
		{"permission, replies active", repliesOn, "permission", permIn, nil, false, 0},
		{"question PreToolUse, replies active", repliesOn, "question", askPre, nil, false, 0},
		{"plan PreToolUse, replies active", repliesOn, "plan", planPre, nil, false, 0},
		{"elicitation question stays legacy", repliesOn, "question", elicit, nil, true, 0},
		{"idle unchanged", repliesOn, "idle", idleIn, nil, true, 0},
		{"finished unchanged", repliesOn, "finished", finished, nil, true, 0},
		{"permission, replies off", "", "permission", permIn, nil, true, 0},
		{"question PreToolUse, replies off", "", "question", askPre, nil, true, 0},
		{"permission, group chat without users", repliesOn, "permission", permIn, map[string]string{"HOOKBELL_TELEGRAM_CHAT_ID": "-100123"}, true, 0},
		{"permission, telegram disabled", repliesOn, "permission", permIn, map[string]string{"HOOKBELL_TELEGRAM_ENABLED": "false"}, true, 0},
		{"permission, respond hook never ran", repliesOn, "permission", permIn, nil, true, -1},
		{"question PreToolUse, respond hook never ran", repliesOn, "question", askPre, nil, true, -1},
		{"plan PreToolUse, respond hook never ran", repliesOn, "plan", planPre, nil, true, -1},
		{"permission, respond hook stale", repliesOn, "permission", permIn, nil, true, 8 * 24 * time.Hour},
		{"permission, respond hook seen 6 days ago", repliesOn, "permission", permIn, nil, false, 6 * 24 * time.Hour},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := setup(t, tc.extra)
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			t.Setenv("HOOKBELL_MIN_TASK_DURATION", "0s")
			if tc.seen >= 0 {
				ago := tc.seen
				if ago == 0 {
					ago = time.Minute
				}
				err := state.OpenDefault().Update(func(s *state.State) error { s.RespondSeen = time.Now().Add(-ago); return nil })
				if err != nil {
					t.Fatal(err)
				}
			}
			code, out := hook(t, tc.kind, tc.in)
			if code != 0 || out != "" {
				t.Fatalf("code=%d stdout=%q", code, out)
			}
			if sent := len(f.slack) > 0; sent != tc.wantSent {
				t.Errorf("slack sent = %v, want %v", sent, tc.wantSent)
			}
		})
	}
}

func TestRespondFailsSilentlyOnBadInput(t *testing.T) {
	setup(t, repliesOn)
	tg := newReplyTG(t)
	fastReplies(t)
	for _, in := range []string{"", "not json", "{}"} {
		code, out := respondRun(t, in)
		if code != 0 || out != "" {
			t.Errorf("%q: code=%d out=%q", in, code, out)
		}
	}
	_ = tg
}

func TestRespondTelegramDownPrintsNothing(t *testing.T) {
	setup(t, repliesOn)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	t.Setenv("HOOKBELL_TELEGRAM_API_URL", srv.URL)
	fastReplies(t)
	start := time.Now()
	code, out := respondRun(t, permReq("Bash", bashReq))
	if code != 0 || out != "" || time.Since(start) > 5*time.Second {
		t.Errorf("code=%d out=%q after %s", code, out, time.Since(start))
	}
}

func TestRunHookRespondOnlyKindThatPrints(t *testing.T) {
	// Defence for the "never prints" rule: with replies off, respond and
	// tool-done stay silent like every other hook.
	setup(t, "")
	for _, k := range []string{"respond", "tool-done"} {
		var out, errb bytes.Buffer
		code := Run([]string{"hook", k}, strings.NewReader(permReq("Bash", bashReq)), &out, &errb)
		if code != 0 || out.Len() != 0 || errb.Len() != 0 {
			t.Errorf("%s: code=%d out=%q err=%q", k, code, out.String(), errb.String())
		}
	}
}

func TestRespondRecordsSeenEvenWhenExitingEarly(t *testing.T) {
	// Not away: respond exits before sending anything, but must still prove it runs.
	setup(t, repliesOn)
	t.Setenv("HOOKBELL_ONLY_WHEN_AWAY", "true")
	t.Setenv("HOOKBELL_HOLD_WHILE_ACTIVE_TIMEOUT", "0")
	old := idleDetector
	idleDetector = func() idle.Detector { return idle.Fixed(0, nil) }
	t.Cleanup(func() { idleDetector = old })
	before := time.Now().Add(-time.Second)
	for _, in := range []string{permReq("Bash", bashReq), "not json", ""} {
		if err := state.OpenDefault().Update(func(s *state.State) error { s.RespondSeen = time.Time{}; return nil }); err != nil {
			t.Fatal(err)
		}
		respondRun(t, in)
		st, _ := state.OpenDefault().Read()
		if st.RespondSeen.Before(before) {
			t.Errorf("input %q: RespondSeen not recorded: %v", in, st.RespondSeen)
		}
	}
}

func TestRespondDoesNotRecordSeenWhenRepliesInactive(t *testing.T) {
	setup(t, "")
	respondRun(t, permReq("Bash", bashReq))
	st, _ := state.OpenDefault().Read()
	if !st.RespondSeen.IsZero() {
		t.Errorf("RespondSeen = %v with replies off", st.RespondSeen)
	}
}

func TestInactiveRepliesDrainStdin(t *testing.T) {
	setup(t, "") // replies disabled
	payload := strings.Repeat("x", 600*1024)
	for _, kind := range []string{"respond", "tool-done"} {
		t.Run(kind, func(t *testing.T) {
			r := strings.NewReader(payload)
			var out, errb bytes.Buffer
			start := time.Now()
			if code := Run([]string{"hook", kind}, r, &out, &errb); code != 0 {
				t.Fatalf("code %d", code)
			}
			if r.Len() != 0 {
				t.Errorf("%d bytes left unread", r.Len())
			}
			if d := time.Since(start); d > 2*time.Second {
				t.Errorf("took %s on a stdin at EOF", d)
			}
			if out.Len() != 0 {
				t.Errorf("stdout %q", out.String())
			}
		})
	}
}

func TestDrainInputNilAndCapped(t *testing.T) {
	drainInput(nil)
	r := strings.NewReader(strings.Repeat("y", 3<<20))
	drainInput(r)
	if left := r.Len(); left != 2<<20 {
		t.Errorf("left %d, want exactly the 1 MiB cap consumed", left)
	}
}

// pickSuffixes returns the buttons of data whose choices are in want, in want's order.
func pickSuffixes(data []string, want ...string) []string {
	var out []string
	for _, w := range want {
		for _, d := range data {
			if strings.HasSuffix(d, ":"+w) {
				out = append(out, d)
			}
		}
	}
	return out
}

func TestRespondQuestionFlowDecision(t *testing.T) {
	setup(t, repliesOn)
	tg := newReplyTG(t)
	fastReplies(t)
	tg.autoTaps = func(d []string) []string { return pickSuffixes(d, "0o1", "1t0", "1t2", "1k") }
	in := `{"questions":[` +
		`{"question":"Tea or coffee?","header":"Drink","options":[{"label":"Tea"},{"label":"Coffee"}],"multiSelect":false},` +
		`{"question":"Extras?","header":"Extras","options":[{"label":"Milk"},{"label":"Sugar"},{"label":"Honey"}],"multiSelect":true}` +
		`],"metadata":{"source":"x"}}`
	code, out := respondRun(t, permReq("AskUserQuestion", in))
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	var m struct {
		Hook struct {
			Decision struct {
				Behavior     string `json:"behavior"`
				UpdatedInput struct {
					Answers   map[string]string `json:"answers"`
					Questions []any             `json:"questions"`
					Metadata  any               `json:"metadata"`
				} `json:"updatedInput"`
			} `json:"decision"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal([]byte(out), &m); err != nil {
		t.Fatalf("stdout is not JSON: %q", out)
	}
	d := m.Hook.Decision
	if d.Behavior != "allow" || d.UpdatedInput.Answers["Tea or coffee?"] != "Coffee" ||
		d.UpdatedInput.Answers["Extras?"] != "Milk, Honey" || len(d.UpdatedInput.Questions) != 2 || d.UpdatedInput.Metadata == nil {
		t.Errorf("decision: %s", out)
	}
	if tg.sentCount() != 2 {
		t.Fatalf("sent %d", tg.sentCount())
	}
	tg.mu.Lock()
	first, second := tg.sent[0]["text"].(string), tg.sent[1]["text"].(string)
	tg.mu.Unlock()
	if !strings.Contains(first, "Question 1/2") || !strings.Contains(first, "Tea or coffee?") ||
		!strings.Contains(second, "Question 2/2") || !strings.Contains(second, "Extras?") {
		t.Errorf("texts:\n%s\n---\n%s", first, second)
	}
	edits := strings.Join(tg.editTexts(), "\n---\n")
	if !strings.Contains(edits, "✅ Coffee (from phone") || !strings.Contains(edits, "✅ Milk, Honey (from phone") {
		t.Errorf("edits:\n%s", edits)
	}
	tg.mu.Lock()
	all := string(mustJSON(tg.edits))
	tg.mu.Unlock()
	if !strings.Contains(all, "☑ Milk") {
		t.Errorf("no toggle refresh: %s", all)
	}
	st, _ := state.OpenDefault().Read()
	for _, p := range st.Pending {
		if p.Resolved != state.ResolvedPhone || p.HasText() || p.Flow == nil || len(p.Flow.Answers) != 2 {
			t.Errorf("pending: %+v", p)
		}
	}
	if log := logOf(t); !strings.Contains(log, `"msg":"decision emitted"`) || !strings.Contains(log, `"choice":"q"`) {
		t.Errorf("log:\n%s", log)
	}
}

// waitPosted waits (up to 5s) until a question flow in state records message
// id on channel ch.
func waitPosted(ch, id string) {
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		st, _ := state.OpenDefault().Read()
		for _, p := range st.Pending {
			if p.Flow == nil {
				continue
			}
			for _, m := range p.Flow.Posted {
				if m.Channel == ch && m.MessageID == id {
					return
				}
			}
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// A later step that cannot be shown must be found before step 0 is posted:
// the channel gets the plain alert and nothing interactive.
func TestRespondLaterStepTooLongGetsPlainAlert(t *testing.T) {
	setup(t, repliesOn)
	tg := newReplyTG(t)
	fastReplies(t)
	desc := jsonStr(strings.Repeat("long description ", 100))
	in := `{"questions":[{"question":"Fine?","options":[{"label":"y"},{"label":"n"}]},` +
		`{"question":"Which?","options":[{"label":"a","description":` + desc + `},{"label":"b","description":` + desc + `},` +
		`{"label":"c","description":` + desc + `}]}]}`
	start := time.Now()
	code, out := respondRun(t, permReq("AskUserQuestion", in))
	if code != 0 || out != "" || time.Since(start) > 3*time.Second {
		t.Fatalf("code=%d out=%q after %v", code, out, time.Since(start))
	}
	if tg.sentCount() != 1 {
		t.Fatalf("sent %d", tg.sentCount())
	}
	body := tg.sent[0]
	if _, has := body["reply_markup"]; has || !strings.Contains(body["text"].(string), "Answer in the app/terminal") {
		t.Errorf("not the plain alert: %v", body)
	}
	if st, _ := state.OpenDefault().Read(); len(st.Pending) != 0 {
		t.Errorf("pending: %+v", st.Pending)
	}
}
