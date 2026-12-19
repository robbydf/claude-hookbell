package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/robbydf/claude-hookbell/internal/channel"
	"github.com/robbydf/claude-hookbell/internal/event"
)

const tok = "123456:ABC-secretTOKEN"

func alert() event.Alert {
	return event.Alert{Kind: event.KindQuestion, SessionID: "SID-9", SessionName: "ref<1>", Project: "p&q",
		Branch: "main", Message: "asks <script>&\"*_~ `x` ```", Tool: "Bash<", Preview: "a <b> ```", Cwd: "/secret/cwd"}
}

func TestSend(t *testing.T) {
	var got map[string]any
	var path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		b, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(b, &got); err != nil {
			t.Errorf("unmarshal: %v", err)
		}
		_, _ = io.WriteString(w, `{"ok":true,"result":{"message_id":42,"chat":{"id":-100777}}}`)
	}))
	defer srv.Close()
	ref, err := New(tok, "-100777", WithBaseURL(srv.URL)).Send(context.Background(), alert(), channel.LevelFull)
	if err != nil {
		t.Fatal(err)
	}
	if ref != (channel.MessageRef{Channel: "telegram", ChatID: "-100777", MessageID: "42"}) {
		t.Errorf("%+v", ref)
	}
	if path != "/bot"+tok+"/sendMessage" || got["parse_mode"] != "HTML" || got["disable_web_page_preview"] != true || got["chat_id"] != "-100777" {
		t.Errorf("%q %v", path, got)
	}
	text := got["text"].(string)
	want := "<b>❓ Question</b>\nProject: p&amp;q\nBranch: main\nSession: ref&lt;1&gt;\n" +
		"asks &lt;script&gt;&amp;\"*_~ `x` ```\nTool: <code>Bash&lt;</code>\n<pre>a &lt;b&gt; ```</pre>"
	if text != want {
		t.Errorf("got  %q\nwant %q", text, want)
	}
	if strings.Contains(text, "SID-9") || strings.Contains(text, "/secret/cwd") {
		t.Error("leak")
	}
}

func TestRenderLevels(t *testing.T) {
	a := alert()
	a.Branch, a.SessionName = "", ""
	m := Render(channel.Fields(a, channel.LevelMinimal))
	if m != "<b>❓ Question</b>\nProject: p&amp;q" {
		t.Errorf("%q", m)
	}
	s := Render(channel.Fields(a, channel.LevelSummary))
	if strings.Contains(s, "<pre>") || !strings.Contains(s, "<code>Bash&lt;</code>") || strings.Contains(s, "Branch:") {
		t.Errorf("%q", s)
	}
}

func TestErrors(t *testing.T) {
	cases := map[string]http.HandlerFunc{
		"api": func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, `{"ok":false,"description":"Bad Request: chat not found `+tok+`"}`)
		},
		"500": func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(500)
			_, _ = io.WriteString(w, "oops "+tok)
		},
	}
	for name, h := range cases {
		srv := httptest.NewServer(h)
		_, err := New(tok, "1", WithBaseURL(srv.URL)).Send(context.Background(), alert(), channel.LevelFull)
		srv.Close()
		if err == nil || strings.Contains(err.Error(), "secretTOKEN") {
			t.Errorf("%s: %v", name, err)
		}
	}
	srv := httptest.NewServer(http.NotFoundHandler())
	base := srv.URL
	srv.Close()
	_, err := New(tok, "1", WithBaseURL(base)).Send(context.Background(), alert(), channel.LevelFull)
	if err == nil || strings.Contains(err.Error(), "secretTOKEN") || strings.Contains(err.Error(), "/bot") {
		t.Errorf("%v", err)
	}
}

func TestTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(2 * time.Second):
		}
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err := New(tok, "1", WithBaseURL(srv.URL)).Send(ctx, alert(), channel.LevelFull)
	if err == nil || strings.Contains(err.Error(), "secretTOKEN") {
		t.Errorf("%v", err)
	}
}

func TestGetMeAndUpdates(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/getMe"):
			_, _ = io.WriteString(w, `{"ok":true,"result":{"username":"hookbot"}}`)
		case strings.HasSuffix(r.URL.Path, "/getUpdates"):
			calls++
			if calls == 1 {
				_, _ = io.WriteString(w, `{"ok":true,"result":[{"update_id":5,"message":{"text":"hi","chat":{"id":9,"type":"private"},"from":{"first_name":"A"}}}]}`)
				return
			}
			var m map[string]any
			b, _ := io.ReadAll(r.Body)
			if err := json.Unmarshal(b, &m); err != nil {
				t.Errorf("unmarshal: %v", err)
			}
			if m["offset"] != float64(6) {
				t.Errorf("offset %v", m["offset"])
			}
			_, _ = io.WriteString(w, `{"ok":true,"result":[{"update_id":6,"message":{"text":"/start","chat":{"id":9,"type":"private"},"from":{"username":"bob","first_name":"Bob"}}},{"update_id":7,"edited_message":{}}]}`)
		}
	}))
	defer srv.Close()
	n := New(tok, "", WithBaseURL(srv.URL))
	if u, err := n.GetMe(context.Background()); err != nil || u != "hookbot" {
		t.Fatal(u, err)
	}
	up, err := n.DiscoverChatID(context.Background(), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if up.ChatID != 9 || up.ChatType != "private" || up.Username != "bob" || up.FirstName != "Bob" || up.Text != "/start" {
		t.Errorf("%+v", up)
	}
}

func TestDiscoverTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"ok":true,"result":[]}`)
		time.Sleep(20 * time.Millisecond)
	}))
	defer srv.Close()
	_, err := New(tok, "", WithBaseURL(srv.URL)).DiscoverChatID(context.Background(), 150*time.Millisecond)
	if err == nil {
		t.Error("want timeout")
	}
}

func TestDiscoverIgnoresStaleStart(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls == 1 { // queued before the wizard started: another user's /start
			_, _ = io.WriteString(w, `{"ok":true,"result":[{"update_id":3,"message":{"text":"/start","chat":{"id":1,"type":"private"},"from":{"first_name":"Stale"}}}]}`)
			return
		}
		_, _ = io.WriteString(w, `{"ok":true,"result":[{"update_id":4,"message":{"text":"/start","chat":{"id":2,"type":"private"},"from":{"first_name":"Fresh"}}}]}`)
	}))
	defer srv.Close()
	up, err := New(tok, "", WithBaseURL(srv.URL)).DiscoverChatID(context.Background(), 5*time.Second)
	if err != nil || up.ChatID != 2 {
		t.Fatalf("%+v %v", up, err)
	}
}

func TestRenderBoundedWithHugeMessage(t *testing.T) {
	a := alert()
	a.Message = strings.Repeat("&", 10000)
	a.Preview = strings.Repeat("&<", 5000)
	for _, lvl := range []channel.Level{channel.LevelSummary, channel.LevelFull} {
		text := Render(channel.Fields(a, lvl))
		if n := len([]rune(text)); n > 4000 {
			t.Errorf("level %v: %d chars", lvl, n)
		}
		for _, tag := range []string{"b", "code", "pre"} {
			if strings.Count(text, "<"+tag+">") != strings.Count(text, "</"+tag+">") {
				t.Errorf("level %v: unbalanced <%s>", lvl, tag)
			}
		}
		if strings.Contains(strings.ReplaceAll(strings.ReplaceAll(strings.ReplaceAll(text, "&amp;", ""), "&lt;", ""), "&gt;", ""), "&") {
			t.Errorf("level %v: cut entity", lvl)
		}
	}
}

func recordingServer(t *testing.T, status int, response string) (*httptest.Server, *[]string, *[]map[string]any) {
	t.Helper()
	var paths []string
	var bodies []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var m map[string]any
		_ = json.Unmarshal(b, &m)
		paths = append(paths, r.URL.Path)
		bodies = append(bodies, m)
		w.WriteHeader(status)
		_, _ = io.WriteString(w, response)
	}))
	t.Cleanup(srv.Close)
	return srv, &paths, &bodies
}

func TestSendWithKeyboardAndFooter(t *testing.T) {
	srv, _, bodies := recordingServer(t, 200, `{"ok":true,"result":{"message_id":9,"chat":{"id":5}}}`)
	n := New(tok, "5", WithBaseURL(srv.URL))
	kb := [][]Button{{{Text: "✅ Allow", Data: "hb:abcdef:a"}, {Text: "❌ Deny", Data: "hb:abcdef:d"}}}
	ref, text, err := n.SendWith(context.Background(), alert(), channel.LevelSummary, SendOptions{Keyboard: kb, Footer: "Answer in <terminal>"})
	if err != nil {
		t.Fatal(err)
	}
	if ref.MessageID != "9" || ref.ChatID != "5" {
		t.Errorf("ref %+v", ref)
	}
	got := (*bodies)[0]
	if got["text"] != text || !strings.HasSuffix(text, "\n\nAnswer in &lt;terminal&gt;") {
		t.Errorf("text %q", text)
	}
	rows := got["reply_markup"].(map[string]any)["inline_keyboard"].([]any)
	btn := rows[0].([]any)[1].(map[string]any)
	if len(rows) != 1 || btn["text"] != "❌ Deny" || btn["callback_data"] != "hb:abcdef:d" {
		t.Errorf("keyboard %v", rows)
	}
	// Plain Send has no keyboard.
	if _, err := n.Send(context.Background(), alert(), channel.LevelSummary); err != nil {
		t.Fatal(err)
	}
	if _, has := (*bodies)[1]["reply_markup"]; has {
		t.Error("plain Send attached a keyboard")
	}
}

func TestGetRepliesCallbacks(t *testing.T) {
	resp := `{"ok":true,"result":[
	 {"update_id":10,"callback_query":{"id":"c1","data":"hb:abcdef:a","from":{"id":77},"message":{"message_id":3,"chat":{"id":-100}}}},
	 {"update_id":11,"message":{"text":"hi","chat":{"id":1,"type":"private"}}},
	 {"update_id":12,"callback_query":{"id":"c2","data":"x","from":{"id":78}}}]}`
	srv, paths, bodies := recordingServer(t, 200, resp)
	cbs, _, next, err := New(tok, "5", WithBaseURL(srv.URL)).GetReplies(context.Background(), 10, 7)
	if err != nil {
		t.Fatal(err)
	}
	if next != 13 || len(cbs) != 2 {
		t.Fatalf("next=%d cbs=%+v", next, cbs)
	}
	if cbs[0] != (Callback{UpdateID: 10, ID: "c1", FromID: 77, Data: "hb:abcdef:a", ChatID: -100, MessageID: 3, HasMessage: true}) {
		t.Errorf("cb0 %+v", cbs[0])
	}
	if cbs[1].HasMessage || cbs[1].FromID != 78 {
		t.Errorf("cb1 %+v", cbs[1])
	}
	b := (*bodies)[0]
	au := b["allowed_updates"].([]any)
	if (*paths)[0] != "/bot"+tok+"/getUpdates" || b["offset"] != float64(10) || b["timeout"] != float64(7) || len(au) != 2 || au[0] != "callback_query" || au[1] != "message" {
		t.Errorf("request %v %v", (*paths)[0], b)
	}
	// No updates: the offset is returned unchanged.
	srv2, _, _ := recordingServer(t, 200, `{"ok":true,"result":[]}`)
	if cbs, _, next, err := New(tok, "5", WithBaseURL(srv2.URL)).GetReplies(context.Background(), 4, 0); err != nil || next != 4 || len(cbs) != 0 {
		t.Errorf("empty: %v %d %v", cbs, next, err)
	}
}

func TestAnswerCallbackAndEditMessage(t *testing.T) {
	srv, paths, bodies := recordingServer(t, 200, `{"ok":true,"result":true}`)
	n := New(tok, "5", WithBaseURL(srv.URL))
	if err := n.AnswerCallback(context.Background(), "cb1", "Allowed"); err != nil {
		t.Fatal(err)
	}
	if err := n.EditMessage(context.Background(), "-100", "33", "<b>x</b>\n\ndone"); err != nil {
		t.Fatal(err)
	}
	a, e := (*bodies)[0], (*bodies)[1]
	if (*paths)[0] != "/bot"+tok+"/answerCallbackQuery" || a["callback_query_id"] != "cb1" || a["text"] != "Allowed" {
		t.Errorf("answer %v", a)
	}
	kb := e["reply_markup"].(map[string]any)["inline_keyboard"].([]any)
	if (*paths)[1] != "/bot"+tok+"/editMessageText" || e["chat_id"] != "-100" || e["message_id"] != float64(33) ||
		e["parse_mode"] != "HTML" || e["text"] != "<b>x</b>\n\ndone" || len(kb) != 0 {
		t.Errorf("edit %v", e)
	}
}

func TestAPIErrorStatusAndRedaction(t *testing.T) {
	srv, _, _ := recordingServer(t, 409, `{"ok":false,"error_code":409,"description":"Conflict: bot `+tok+` busy"}`)
	_, _, _, err := New(tok, "5", WithBaseURL(srv.URL)).GetReplies(context.Background(), 0, 0)
	var ae *APIError
	if !errors.As(err, &ae) || ae.Status != 409 || ae.Method != "getUpdates" {
		t.Fatalf("err = %v", err)
	}
	if strings.Contains(err.Error(), tok) {
		t.Errorf("token leaked: %v", err)
	}
}

func sendCapture(t *testing.T) (*Notifier, *[]map[string]any) {
	t.Helper()
	var got []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var m map[string]any
		_ = json.Unmarshal(b, &m)
		got = append(got, m)
		_, _ = io.WriteString(w, `{"ok":true,"result":{"message_id":1,"chat":{"id":5}}}`)
	}))
	t.Cleanup(srv.Close)
	return New(tok, "5", WithBaseURL(srv.URL)), &got
}

func TestSendReviewShowsFullContentAndLabelsDescription(t *testing.T) {
	n, got := sendCapture(t)
	a := event.Alert{Kind: event.KindPermission, Project: "p", Message: "Claude needs your permission to use Bash", Tool: "Bash", Preview: "SHORT PREVIEW"}
	content := "echo hi\nrm -rf <dir> && true\u202e"
	_, text, err := n.SendWith(context.Background(), a, channel.LevelFull, SendOptions{
		Review: &Review{Description: "List files", Content: content}, Footer: "foot",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "<pre>echo hi\nrm -rf &lt;dir&gt; &amp;&amp; true</pre>") {
		t.Errorf("command not shown escaped and sanitized: %q", text)
	}
	if !strings.Contains(text, "Claude's description: List files") {
		t.Errorf("description not labelled: %q", text)
	}
	if strings.Contains(text, "SHORT PREVIEW") {
		t.Errorf("legacy preview shown next to the full content: %q", text)
	}
	if len(*got) != 1 {
		t.Fatalf("requests: %d", len(*got))
	}
}

func TestSendReviewTooLongIsNotSentAndNeverCut(t *testing.T) {
	n, got := sendCapture(t)
	a := event.Alert{Kind: event.KindPermission, Project: "p", Message: "m", Tool: "Bash"}
	// 2900 raw runes, but each "<" escapes to four characters.
	content := strings.Repeat("<", 2900)
	_, _, err := n.SendWith(context.Background(), a, channel.LevelFull, SendOptions{Review: &Review{Content: content}})
	if !errors.Is(err, ErrTooLong) {
		t.Fatalf("err = %v, want ErrTooLong", err)
	}
	if len(*got) != 0 {
		t.Errorf("a too-long message was sent anyway: %v", *got)
	}
	// Just under the limit is sent whole.
	_, text, err := n.SendWith(context.Background(), a, channel.LevelFull, SendOptions{Review: &Review{Content: strings.Repeat("x", 3500)}})
	if err != nil || !strings.Contains(text, strings.Repeat("x", 3500)) {
		t.Errorf("err=%v, content cut", err)
	}
}

func TestSendStripsControlAndBidiFromEveryField(t *testing.T) {
	n, _ := sendCapture(t)
	a := event.Alert{Kind: event.KindPermission, Project: "p\u202e", Branch: "b\x07", SessionName: "s\u2066", Message: "m\u200f", Tool: "t\x1b", Preview: "v\u061c"}
	_, text, err := n.SendWith(context.Background(), a, channel.LevelFull, SendOptions{Footer: "f\u202e", Lines: []string{"l\u202e"}})
	if err != nil {
		t.Fatal(err)
	}
	if channel.Sanitize(text) != text {
		t.Errorf("unsanitized text: %q", text)
	}
}

func TestWebhookURL(t *testing.T) {
	for _, tc := range []struct {
		name, body, want string
		wantErr          bool
	}{
		{"none", `{"ok":true,"result":{"url":"","pending_update_count":0}}`, "", false},
		{"set", `{"ok":true,"result":{"url":"https://example.com/hook"}}`, "https://example.com/hook", false},
		{"api error", `{"ok":false,"description":"nope"}`, "", true},
		{"bad result", `{"ok":true,"result":"x"}`, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !strings.HasSuffix(r.URL.Path, "/getWebhookInfo") {
					t.Errorf("path %s", r.URL.Path)
				}
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()
			got, err := New(tok, "", WithBaseURL(srv.URL)).WebhookURL(context.Background())
			if (err != nil) != tc.wantErr || got != tc.want {
				t.Errorf("got %q, %v", got, err)
			}
		})
	}
}

func TestSendReviewShowsWarningsAndNotes(t *testing.T) {
	n, _ := sendCapture(t)
	a := event.Alert{Kind: event.KindPermission, Project: "p", Message: "m", Tool: "Bash"}
	_, text, err := n.SendWith(context.Background(), a, channel.LevelFull, SendOptions{
		Review: &Review{Warnings: []string{"⚠️ Runs OUTSIDE the sandbox"}, Content: "make",
			Notes: []string{"Timeout: 5s", "Also grants:", "Bash: a\nfake line"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	w, c := strings.Index(text, "<b>⚠️ Runs OUTSIDE the sandbox</b>"), strings.Index(text, "<pre>make</pre>")
	if w < 0 || c < 0 || w > c {
		t.Errorf("warning not above the command: %q", text)
	}
	if !strings.Contains(text, "</pre>\nTimeout: 5s\nAlso grants:\nBash: a fake line") {
		t.Errorf("notes: %q", text)
	}
}

func TestSendReviewDescriptionIsOneCappedLine(t *testing.T) {
	n, _ := sendCapture(t)
	a := event.Alert{Kind: event.KindPermission, Project: "p", Message: "m", Tool: "Bash"}
	desc := "first\n\nTool: <code>fake</code>\n   second " + strings.Repeat("y", 300)
	_, text, err := n.SendWith(context.Background(), a, channel.LevelFull, SendOptions{Review: &Review{Description: desc, Content: "c"}})
	if err != nil {
		t.Fatal(err)
	}
	line := strings.Split(strings.Split(text, "Claude's description: ")[1], "\n")[0]
	if !strings.HasPrefix(line, "first Tool: &lt;code&gt;fake&lt;/code&gt; second yyy") || !strings.HasSuffix(line, "…") {
		t.Errorf("description line: %q", line)
	}
	if n := len([]rune(line)); n > 200+40 { // 200 runes before escaping
		t.Errorf("description not capped: %d runes", n)
	}
}

func TestLenCountsUTF16Units(t *testing.T) {
	if got := Len("a😀é"); got != 4 {
		t.Errorf("Len = %d, want 4", got)
	}
	// 2000 emoji are 2000 runes but 4000 UTF-16 units: plus the header it does not fit.
	n, got := sendCapture(t)
	a := event.Alert{Kind: event.KindPermission, Project: "p", Message: "m", Tool: "Bash"}
	_, _, err := n.SendWith(context.Background(), a, channel.LevelFull, SendOptions{Review: &Review{Content: strings.Repeat("😀", 2000)}})
	if !errors.Is(err, ErrTooLong) || len(*got) != 0 {
		t.Errorf("err=%v sent=%d", err, len(*got))
	}
	// Render shrinks by UTF-16 units too.
	r := channel.Rendered{Title: "t", Project: "p", Message: strings.Repeat("😀", 3000)}
	if l := Len(Render(r)); l > 4096 {
		t.Errorf("rendered %d units", l)
	}
}

func TestIsTooLong(t *testing.T) {
	tooLong := &APIError{Method: "sendMessage", Status: 400, Description: "Bad Request: message is too long"}
	if !IsTooLong(tooLong) || !IsTooLong(fmt.Errorf("wrap: %w", tooLong)) {
		t.Error("too long not recognised")
	}
	if IsTooLong(&APIError{Status: 400, Description: "Bad Request: can't parse entities"}) ||
		IsTooLong(&APIError{Status: 500, Description: "too long"}) || IsTooLong(errors.New("too long")) {
		t.Error("false positive")
	}
}

func TestClosingFallsBackToHeadline(t *testing.T) {
	short := "<b>Head</b>\nbody"
	if got := Closing(short, "done <1>"); got != short+"\n\ndone &lt;1&gt;" {
		t.Errorf("short: %q", got)
	}
	long := "<b>Head</b>\n" + strings.Repeat("x", 3990)
	got := Closing(long, "done")
	if got != "<b>Head</b>\n\ndone" {
		t.Errorf("long: %q", got)
	}
}

func TestBotID(t *testing.T) {
	if got := New(tok, "5").BotID(); got != "123456" {
		t.Errorf("BotID = %q", got)
	}
}

func TestTelegramRetryClassification(t *testing.T) {
	respond := func(code int, body, retryAfterHeader string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if retryAfterHeader != "" {
				w.Header().Set("Retry-After", retryAfterHeader)
			}
			w.WriteHeader(code)
			_, _ = io.WriteString(w, body)
		}
	}
	cases := []struct {
		name      string
		handler   http.HandlerFunc
		failFor   int // -1 = always
		retries   int
		wantCalls int
		wantErr   bool
		wantWaits []time.Duration
	}{
		{"500 then ok", respond(500, `{"ok":false}`, ""), 1, 2, 2, false, []time.Duration{time.Second}},
		{"502 html body then ok", respond(502, `<html>bad gateway</html>`, ""), 1, 2, 2, false, []time.Duration{time.Second}},
		{"429 retry_after honoured", respond(429, `{"ok":false,"error_code":429,"description":"Too Many Requests: retry after 5","parameters":{"retry_after":5}}`, ""), 1, 2, 2, false, []time.Duration{5 * time.Second}},
		{"429 retry_after capped", respond(429, `{"ok":false,"parameters":{"retry_after":300}}`, ""), 1, 2, 2, false, []time.Duration{channel.MaxWait}},
		{"429 without hint uses backoff", respond(429, `{"ok":false}`, ""), 1, 2, 2, false, []time.Duration{time.Second}},
		{"429 header fallback", respond(429, `{"ok":false}`, "2"), 1, 2, 2, false, []time.Duration{2 * time.Second}},
		{"gives up after max", respond(500, `{"ok":false}`, ""), -1, 2, 3, true, []time.Duration{time.Second, 3 * time.Second}},
		{"retries=0 disables", respond(500, `{"ok":false}`, ""), -1, 0, 1, true, nil},
		{"400 not retried", respond(400, `{"ok":false,"description":"Bad Request: chat not found"}`, ""), -1, 2, 1, true, nil},
		{"401 not retried", respond(401, `{"ok":false,"description":"Unauthorized"}`, ""), -1, 2, 1, true, nil},
		{"403 not retried", respond(403, `{"ok":false,"description":"Forbidden: bot was blocked"}`, ""), -1, 2, 1, true, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				if tc.failFor < 0 || calls <= tc.failFor {
					tc.handler(w, r)
					return
				}
				_, _ = io.WriteString(w, `{"ok":true,"result":{"message_id":42,"chat":{"id":1}}}`)
			}))
			defer srv.Close()
			var waits []time.Duration
			p := channel.RetryPolicy{
				Retries: tc.retries,
				Sleep:   func(_ context.Context, d time.Duration) error { waits = append(waits, d); return nil },
				Jitter:  func() time.Duration { return 0 },
			}
			n := New(tok, "1", WithBaseURL(srv.URL))
			_, err := p.Do(context.Background(), func(ctx context.Context) error {
				_, err := n.Send(ctx, alert(), channel.LevelFull)
				return err
			})
			if calls != tc.wantCalls || (err != nil) != tc.wantErr {
				t.Errorf("calls=%d err=%v", calls, err)
			}
			if len(waits) != len(tc.wantWaits) {
				t.Fatalf("waits=%v want %v", waits, tc.wantWaits)
			}
			for i := range waits {
				if waits[i] != tc.wantWaits[i] {
					t.Errorf("wait %d = %s want %s", i, waits[i], tc.wantWaits[i])
				}
			}
			if err != nil && strings.Contains(err.Error(), tok) {
				t.Errorf("token leaked: %v", err)
			}
			var ae *APIError
			if err != nil && strings.Contains(tc.name, "400") && !errors.As(err, &ae) {
				t.Errorf("APIError must stay reachable: %v", err)
			}
		})
	}
}

func TestTelegramDialErrorTransientNoLeak(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	base := srv.URL
	srv.Close()
	_, err := New(tok, "1", WithBaseURL(base)).Send(context.Background(), alert(), channel.LevelFull)
	if _, ok := channel.IsTransient(err); !ok {
		t.Errorf("dial error should be transient: %v", err)
	}
	if strings.Contains(err.Error(), tok) {
		t.Errorf("leak: %v", err)
	}
}

func TestRenderAccountLine(t *testing.T) {
	out := Render(channel.Rendered{Title: "t", Project: "p", Account: "a<b>@x.co"})
	if !strings.Contains(out, "\nAccount: a&lt;b&gt;@x.co") {
		t.Errorf("account line missing or unescaped: %q", out)
	}
	if strings.Contains(Render(channel.Rendered{Title: "t", Project: "p"}), "Account") {
		t.Error("account line shown when empty")
	}
}

func TestSendHeldLineNeverCostsAStrictMessageItsFit(t *testing.T) {
	n, _ := sendCapture(t)
	a := event.Alert{Kind: event.KindPermission, Project: "p", Message: "m", Tool: "Bash", HeldFor: 3 * time.Minute}
	base := a
	base.HeldFor = 0
	_, text, err := n.SendWith(context.Background(), base, channel.LevelFull, SendOptions{Review: &Review{Content: strings.Repeat("x", 3000)}})
	if err != nil {
		t.Fatal(err)
	}
	room := textLimit - Len(text)
	// Exactly at the limit without the Held line: still sent whole, no Held line.
	_, text, err = n.SendWith(context.Background(), a, channel.LevelFull, SendOptions{Review: &Review{Content: strings.Repeat("x", 3000+room)}})
	if err != nil || strings.Contains(text, "Held:") {
		t.Fatalf("err=%v held=%v: a full message must still be sent, without the line", err, strings.Contains(text, "Held:"))
	}
	// With room to spare the line is there.
	_, text, err = n.SendWith(context.Background(), a, channel.LevelFull, SendOptions{Review: &Review{Content: strings.Repeat("x", 3000)}})
	if err != nil || !strings.Contains(text, "Held: 3m") {
		t.Errorf("err=%v text lacks the held line: %q", err, text)
	}
}

func TestGetRepliesParsesBoth(t *testing.T) {
	resp := `{"ok":true,"result":[
	 {"update_id":10,"callback_query":{"id":"c1","data":"d","from":{"id":77},"message":{"message_id":3,"chat":{"id":-100}}}},
	 {"update_id":11,"message":{"message_id":9,"text":"Use Redis","from":{"id":77},"chat":{"id":-100},"reply_to_message":{"message_id":8}}},
	 {"update_id":12,"message":{"message_id":10,"text":"not a reply","from":{"id":77},"chat":{"id":-100}}}]}`
	srv, _, _ := recordingServer(t, 200, resp)
	cbs, msgs, next, err := New(tok, "5", WithBaseURL(srv.URL)).GetReplies(context.Background(), 10, 0)
	if err != nil {
		t.Fatal(err)
	}
	if next != 13 || len(cbs) != 1 || len(msgs) != 2 {
		t.Fatalf("next=%d cbs=%+v msgs=%+v", next, cbs, msgs)
	}
	want := ReplyMessage{UpdateID: 11, ChatID: -100, MessageID: 9, FromID: 77, ReplyTo: 8, Text: "Use Redis"}
	if msgs[0] != want {
		t.Errorf("msg0 %+v", msgs[0])
	}
	if msgs[1].ReplyTo != 0 {
		t.Errorf("msg1 %+v", msgs[1])
	}
}

func TestSendForceReplyAndText(t *testing.T) {
	srv, _, bodies := recordingServer(t, 200, `{"ok":true,"result":{"message_id":55,"chat":{"id":-100}}}`)
	n := New(tok, "5", WithBaseURL(srv.URL))
	id, err := n.SendForceReply(context.Background(), "-100", "type here")
	if err != nil || id != "55" {
		t.Fatalf("%q %v", id, err)
	}
	b := (*bodies)[0]
	rm, _ := b["reply_markup"].(map[string]any)
	if b["chat_id"] != "-100" || b["text"] != "type here" || rm["force_reply"] != true || rm["input_field_placeholder"] != "Your answer" {
		t.Errorf("body %v", b)
	}
	if err := n.SendText(context.Background(), "-100", "hello"); err != nil {
		t.Fatal(err)
	}
	if b := (*bodies)[1]; b["text"] != "hello" || b["parse_mode"] != nil {
		t.Errorf("body %v", b)
	}
}
