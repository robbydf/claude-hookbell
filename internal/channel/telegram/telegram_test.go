package telegram

import (
	"context"
	"encoding/json"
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
