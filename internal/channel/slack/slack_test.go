package slack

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

const tok = "xoxb-123-secret-token"

func alert() event.Alert {
	return event.Alert{Kind: event.KindPermission, SessionID: "SID-9", SessionName: "ref<1>", Project: "p&q",
		Branch: "main", Message: "needs <script>&\"*_~ `x` ```", Tool: "Bash", Preview: "a ``` b <c>", Cwd: "/secret/cwd"}
}

func TestBotSend(t *testing.T) {
	var got map[string]any
	var auth, path, ct string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth, path, ct = r.Header.Get("Authorization"), r.URL.Path, r.Header.Get("Content-Type")
		b, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(b, &got); err != nil {
			t.Errorf("unmarshal: %v", err)
		}
		_, _ = io.WriteString(w, `{"ok":true,"channel":"D1","ts":"1.2"}`)
	}))
	defer srv.Close()
	ref, err := NewBot(tok, "C1", WithBaseURL(srv.URL)).Send(context.Background(), alert(), channel.LevelFull)
	if err != nil {
		t.Fatal(err)
	}
	if ref != (channel.MessageRef{Channel: "slack", ChatID: "D1", MessageID: "1.2"}) {
		t.Errorf("%+v", ref)
	}
	if auth != "Bearer "+tok || path != "/chat.postMessage" || !strings.HasPrefix(ct, "application/json") {
		t.Errorf("%q %q %q", auth, path, ct)
	}
	if got["channel"] != "C1" || got["unfurl_links"] != false || got["unfurl_media"] != false {
		t.Errorf("%v", got)
	}
	if got["text"] != "🔐 Permission · p&amp;q · ref&lt;1&gt;" {
		t.Errorf("fallback %q", got["text"])
	}
	all, _ := json.Marshal(got)
	if strings.Contains(string(all), "SID-9") || strings.Contains(string(all), "/secret/cwd") {
		t.Error("leak")
	}
}

func TestRenderFull(t *testing.T) {
	text, _ := Render(channel.Fields(alert(), channel.LevelFull))
	want := "*🔐 Permission*\nProject: p&amp;q\nBranch: main\nSession: ref&lt;1&gt;\n" +
		"needs &lt;script&gt;&amp;\"*_~ `x` ˋˋˋ\nTool: Bash\n```\na ˋˋˋ b &lt;c&gt;\n```"
	if !strings.HasPrefix(text, want[:strings.Index(want, "```")]) {
		t.Error(text)
	}
	if strings.Contains(text, "<script>") || strings.Contains(text, "<c>") {
		t.Error(text)
	}
	if !strings.Contains(text, "```\na ˋˋˋ b &lt;c&gt;\n```") {
		t.Error(text)
	}
	if !strings.HasPrefix(text, "*🔐 Permission*\nProject: p&amp;q\nBranch: main\nSession: ref&lt;1&gt;\n") {
		t.Error(text)
	}
	// only the preview fences remain as ``` in the preview block
	if i := strings.Index(text, "```\na"); strings.Count(text[i:], "```") != 2 {
		t.Error(text)
	}
}

func TestRenderMinimalAndOmit(t *testing.T) {
	a := alert()
	text, _ := Render(channel.Fields(a, channel.LevelMinimal))
	for _, s := range []string{"script", "Bash", "Tool:", "```"} {
		if strings.Contains(text, s) {
			t.Errorf("minimal has %q: %s", s, text)
		}
	}
	a.Branch, a.SessionName = "", ""
	text, fb := Render(channel.Fields(a, channel.LevelSummary))
	if strings.Contains(text, "Branch:") || strings.Contains(text, "Session:") || strings.Contains(text, "```") {
		t.Error(text)
	}
	if !strings.Contains(text, "Tool: Bash") || fb != "🔐 Permission · p&amp;q" {
		t.Error(text, fb)
	}
}

func TestBotErrors(t *testing.T) {
	cases := map[string]http.HandlerFunc{
		"api": func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, `{"ok":false,"error":"channel_not_found"}`)
		},
		"500": func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(500); _, _ = io.WriteString(w, tok) },
		"bad": func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, `nope`) },
	}
	for name, h := range cases {
		srv := httptest.NewServer(h)
		_, err := NewBot(tok, "C", WithBaseURL(srv.URL)).Send(context.Background(), alert(), channel.LevelFull)
		srv.Close()
		if err == nil || strings.Contains(err.Error(), tok) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// closed server: url.Error must not leak
	srv := httptest.NewServer(http.NotFoundHandler())
	base := srv.URL
	srv.Close()
	_, err := NewBot(tok, "C", WithBaseURL(base+"/"+tok)).Send(context.Background(), alert(), channel.LevelFull)
	if err == nil || strings.Contains(err.Error(), tok) || strings.Contains(err.Error(), base) {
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
	if _, err := NewBot(tok, "C", WithBaseURL(srv.URL)).Send(ctx, alert(), channel.LevelFull); err == nil {
		t.Error("want error")
	}
	if _, err := NewWebhook(srv.URL+"/services/T/B/X", WithHTTPClient(srv.Client())).Send(ctx, alert(), channel.LevelFull); err == nil {
		t.Error("want error")
	}
}

func TestWebhook(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(b, &got); err != nil {
			t.Errorf("unmarshal: %v", err)
		}
		_, _ = io.WriteString(w, "ok")
	}))
	defer srv.Close()
	ref, err := NewWebhook(srv.URL).Send(context.Background(), alert(), channel.LevelSummary)
	if err != nil || ref != (channel.MessageRef{Channel: "slack"}) {
		t.Fatal(ref, err)
	}
	if s, _ := got["text"].(string); !strings.HasPrefix(s, "*🔐 Permission*") || strings.Contains(s, "<script>") {
		t.Errorf("%v", got)
	}
}

func TestWebhookErrors(t *testing.T) {
	for _, code := range []int{500, 200} {
		var u string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(code)
			_, _ = io.WriteString(w, "no_service "+u)
		}))
		u = srv.URL + "/services/T0/B0/SECRETSECRET"
		_, err := NewWebhook(u).Send(context.Background(), alert(), channel.LevelFull)
		srv.Close()
		if err == nil || strings.Contains(err.Error(), "SECRETSECRET") || strings.Contains(err.Error(), srv.URL) {
			t.Errorf("%d: %v", code, err)
		}
	}
	srv := httptest.NewServer(http.NotFoundHandler())
	u := srv.URL + "/services/T0/B0/SECRETSECRET"
	srv.Close()
	_, err := NewWebhook(u).Send(context.Background(), alert(), channel.LevelFull)
	if err == nil || strings.Contains(err.Error(), "SECRETSECRET") {
		t.Errorf("%v", err)
	}
}

func TestHelpers(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		switch r.URL.Path {
		case "/auth.test":
			_, _ = io.WriteString(w, `{"ok":true,"user_id":"U1","team":"Acme"}`)
		case "/conversations.open":
			var m map[string]any
			if err := json.Unmarshal(b, &m); err != nil {
				t.Errorf("unmarshal: %v", err)
			}
			if m["users"] != "U1" {
				t.Errorf("%v", m)
			}
			_, _ = io.WriteString(w, `{"ok":true,"channel":{"id":"D9"}}`)
		}
	}))
	defer srv.Close()
	u, team, err := AuthTest(context.Background(), tok, WithBaseURL(srv.URL))
	if err != nil || u != "U1" || team != "Acme" {
		t.Fatal(u, team, err)
	}
	id, err := OpenDM(context.Background(), tok, "U1", WithBaseURL(srv.URL))
	if err != nil || id != "D9" {
		t.Fatal(id, err)
	}
}

func TestRenderBoundedWithHugeMessage(t *testing.T) {
	a := alert()
	a.Message = strings.Repeat("&", 10000)
	a.Preview = strings.Repeat("&<", 5000)
	for _, lvl := range []channel.Level{channel.LevelSummary, channel.LevelFull} {
		text, _ := Render(channel.Fields(a, lvl))
		if n := len([]rune(text)); n > 2900 {
			t.Errorf("level %v: %d chars", lvl, n)
		}
		if strings.Count(text, "```")%2 != 0 {
			t.Errorf("level %v: unbalanced code fence", lvl)
		}
		if strings.Contains(strings.ReplaceAll(strings.ReplaceAll(strings.ReplaceAll(text, "&amp;", ""), "&lt;", ""), "&gt;", ""), "&") {
			t.Errorf("level %v: cut entity", lvl)
		}
	}
}
