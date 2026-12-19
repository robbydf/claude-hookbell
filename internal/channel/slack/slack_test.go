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
		"needs &lt;script&gt;&amp;\"∗＿∼ ˋxˋ ˋˋˋ\nTool: Bash\n```\na ˋˋˋ b &lt;c&gt;\n```"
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
	u, team, _, err := AuthTest(context.Background(), tok, WithBaseURL(srv.URL))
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

// retryOnce runs send through a RetryPolicy with instant, recorded sleeps.
func retryOnce(t *testing.T, retries int, send func() error) (attempts int, waits []time.Duration, err error) {
	t.Helper()
	p := channel.RetryPolicy{
		Retries: retries,
		Sleep:   func(_ context.Context, d time.Duration) error { waits = append(waits, d); return nil },
		Jitter:  func() time.Duration { return 0 },
	}
	attempts, err = p.Do(context.Background(), func(context.Context) error { return send() })
	return attempts, waits, err
}

func TestSlackRetryClassification(t *testing.T) {
	cases := []struct {
		name      string
		handler   http.HandlerFunc // response while failing
		failFor   int              // failing requests before a success (-1 = always)
		webhook   bool
		retries   int
		wantCalls int
		wantErr   bool
		wantWaits []time.Duration
	}{
		{"500 then ok", status(500, ""), 1, false, 2, 2, false, []time.Duration{time.Second}},
		{"503 then 502 then ok", status(503, ""), 2, false, 2, 3, false, []time.Duration{time.Second, 3 * time.Second}},
		{"429 honours Retry-After", status(429, "4"), 1, false, 2, 2, false, []time.Duration{4 * time.Second}},
		{"429 huge Retry-After is capped", status(429, "60"), 1, false, 2, 2, false, []time.Duration{channel.MaxWait}},
		{"ratelimited API error retried", apiErr("ratelimited"), 1, false, 2, 2, false, []time.Duration{time.Second}},
		{"gives up after max", status(500, ""), -1, false, 2, 3, true, []time.Duration{time.Second, 3 * time.Second}},
		{"retries=0 disables", status(500, ""), -1, false, 0, 1, true, nil},
		{"400 not retried", status(400, ""), -1, false, 2, 1, true, nil},
		{"403 not retried", status(403, ""), -1, false, 2, 1, true, nil},
		{"invalid_auth not retried", apiErr("invalid_auth"), -1, false, 2, 1, true, nil},
		{"channel_not_found not retried", apiErr("channel_not_found"), -1, false, 2, 1, true, nil},
		{"webhook 503 then ok", status(503, ""), 1, true, 2, 2, false, []time.Duration{time.Second}},
		{"webhook 429 Retry-After", status(429, "2"), 1, true, 2, 2, false, []time.Duration{2 * time.Second}},
		{"webhook 404 not retried", status(404, ""), -1, true, 2, 1, true, nil},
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
				if tc.webhook {
					_, _ = io.WriteString(w, "ok")
					return
				}
				_, _ = io.WriteString(w, `{"ok":true,"channel":"C1","ts":"1.2"}`)
			}))
			defer srv.Close()
			var n channel.Notifier = NewBot(tok, "C1", WithBaseURL(srv.URL))
			if tc.webhook {
				n = NewWebhook(srv.URL + "/services/T/B/X")
			}
			_, waits, err := retryOnce(t, tc.retries, func() error {
				_, err := n.Send(context.Background(), alert(), channel.LevelFull)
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
		})
	}
}

func status(code int, retryAfter string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if retryAfter != "" {
			w.Header().Set("Retry-After", retryAfter)
		}
		w.WriteHeader(code)
	}
}

func apiErr(code string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"ok":false,"error":"`+code+`"}`)
	}
}

func TestSlackConnectionRefusedIsTransient(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	base := srv.URL
	srv.Close()
	_, err := NewBot(tok, "C", WithBaseURL(base)).Send(context.Background(), alert(), channel.LevelFull)
	if _, ok := channel.IsTransient(err); !ok {
		t.Errorf("dial error should be transient: %v", err)
	}
	// A cancelled context is not.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = NewBot(tok, "C", WithBaseURL(base)).Send(ctx, alert(), channel.LevelFull)
	if _, ok := channel.IsTransient(err); ok {
		t.Errorf("cancel should not be transient: %v", err)
	}
}

func TestSlackTimeoutIsTransient(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-release }))
	defer srv.Close()
	defer close(release)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	_, err := NewBot(tok, "C", WithBaseURL(srv.URL)).Send(ctx, alert(), channel.LevelFull)
	if _, ok := channel.IsTransient(err); !ok {
		t.Errorf("timeout should be transient: %v", err)
	}
}

func TestRenderAccountLine(t *testing.T) {
	a := alert()
	a.Account = "a<b>@x.co"
	text, fallback := Render(channel.Fields(a, channel.LevelSummary))
	if !strings.Contains(text, "\nAccount: a&lt;b&gt;@x.co") {
		t.Errorf("account line missing or unescaped: %q", text)
	}
	if strings.Contains(fallback, "x.co") {
		t.Errorf("account in fallback text: %q", fallback)
	}
	text, _ = Render(channel.Fields(a, channel.LevelMinimal))
	if strings.Contains(text, "Account") || strings.Contains(text, "x.co") {
		t.Errorf("minimal leaked the account: %q", text)
	}
	text, _ = Render(channel.Fields(alert(), channel.LevelFull))
	if strings.Contains(text, "Account") {
		t.Errorf("account line shown with no account: %q", text)
	}
}

func TestEscDefusesMrkdwn(t *testing.T) {
	for in, want := range map[string]string{
		"*bold* _it_ ~st~ `code`": "∗bold∗ ＿it＿ ∼st∼ ˋcodeˋ",
		"feature_branch_2":        "feature_branch_2",
		"<!channel> & x":          "&lt;!channel&gt; &amp; x",
	} {
		if got := esc(in); got != want {
			t.Errorf("esc(%q) = %q, want %q", in, got, want)
		}
	}
	text, _ := Render(channel.Fields(event.Alert{Kind: event.KindPermission, Project: "*p*", SessionName: "a\nTool: Read"}, channel.LevelFull))
	if strings.Contains(text, "*p*") || strings.Contains(text, "\nTool: Read") {
		t.Errorf("header not neutralised:\n%s", text)
	}
}

func TestScopesFromHeader(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-OAuth-Scopes", "chat:write, im:write,channels:history")
		_, _ = io.WriteString(w, `{"ok":true,"user_id":"U1","team":"Acme"}`)
	}))
	defer srv.Close()
	a := NewAPI("xoxb-tok", WithBaseURL(srv.URL))
	if _, known := a.Scopes(); known {
		t.Error("known before any call")
	}
	if _, _, err := a.AuthTest(context.Background()); err != nil {
		t.Fatal(err)
	}
	got, known := a.Scopes()
	if !known || len(got) != 3 || got[2] != "channels:history" {
		t.Errorf("scopes = %v, %v", got, known)
	}
	_, _, scopes, err := AuthTest(context.Background(), "xoxb-tok", WithBaseURL(srv.URL))
	if err != nil || len(scopes) != 3 {
		t.Errorf("AuthTest scopes = %v, %v", scopes, err)
	}
}

func TestScopesUnknownWithoutHeader(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer srv.Close()
	a := NewAPI("xoxb-tok", WithBaseURL(srv.URL))
	_, _, _ = a.AuthTest(context.Background())
	if _, known := a.Scopes(); known {
		t.Error("known without a header")
	}
}

func TestHasHistoryScope(t *testing.T) {
	all := []string{"channels:history", "groups:history", "im:history", "mpim:history"}
	tests := []struct {
		scopes []string
		ch     string
		want   bool
	}{
		{[]string{"channels:history"}, "C123", true},
		{[]string{"channels:history"}, "G1", false},
		{[]string{"im:history"}, "D1", true},
		{[]string{"groups:history"}, "G1", true},
		{[]string{"channels:history", "groups:history", "im:history"}, "X1", false},
		{all, "X1", true},
		{nil, "C1", false},
	}
	for _, tc := range tests {
		if got := HasHistoryScope(tc.scopes, tc.ch); got != tc.want {
			t.Errorf("HasHistoryScope(%v, %q) = %v", tc.scopes, tc.ch, got)
		}
	}
	if got := MissingHistoryScopes([]string{"channels:history"}, "C1"); len(got) != 0 {
		t.Errorf("%v", got)
	}
	if got := MissingHistoryScopes([]string{"chat:write"}, "D1"); len(got) != 1 || got[0] != "im:history" {
		t.Errorf("%v", got)
	}
	if got := MissingHistoryScopes([]string{"im:history"}, "X1"); len(got) != 3 {
		t.Errorf("%v", got)
	}
}

func TestPostThreadAndEscape(t *testing.T) {
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &body)
		_, _ = io.WriteString(w, `{"ok":true,"ts":"9.9"}`)
	}))
	defer srv.Close()
	ts, err := NewAPI("xoxb-tok", WithBaseURL(srv.URL)).PostThread(context.Background(), "C1", "1.1", "hi")
	if err != nil || ts != "9.9" {
		t.Fatal(ts, err)
	}
	if body["channel"] != "C1" || body["thread_ts"] != "1.1" || body["text"] != "hi" {
		t.Errorf("%v", body)
	}
	if got := EscapeMrkdwn("a & <b> &amp;"); got != "a &amp; &lt;b&gt; &amp;amp;" {
		t.Errorf("%q", got)
	}
}

func TestScopesEmptyHeaderIsKnown(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-OAuth-Scopes", "")
		_, _ = io.WriteString(w, `{"ok":true,"user_id":"U1","team":"Acme"}`)
	}))
	defer srv.Close()
	_, _, scopes, err := AuthTest(context.Background(), "xoxb-tok", WithBaseURL(srv.URL))
	if err != nil || scopes == nil || len(scopes) != 0 {
		t.Errorf("scopes = %#v, %v", scopes, err)
	}
	a := NewAPI("xoxb-tok", WithBaseURL(srv.URL))
	_, _, _ = a.AuthTest(context.Background())
	if got, known := a.Scopes(); !known || got == nil {
		t.Errorf("Scopes = %#v, %v", got, known)
	}
}
