package slack

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/robbydf/claude-hookbell/internal/channel/slack/slacktest"
	"github.com/robbydf/claude-hookbell/internal/logx"
)

func TestValidateSocketURL(t *testing.T) {
	tests := []struct {
		url      string
		loopback bool
		ok       bool
	}{
		{"wss://wss-primary.slack.com/link/?ticket=abc&app_id=A1", false, true},
		{"wss://wss-backup.slack.com/link/?ticket=abc", false, true},
		{"wss://slack.com/link", false, true},
		{"wss://wss-primary.slack.com:443/link", false, true},
		{"wss://WSS-PRIMARY.SLACK.COM/link", false, true},
		{"ws://wss-primary.slack.com/link", false, false},    // not TLS
		{"https://wss-primary.slack.com/link", false, false}, // wrong scheme
		{"wss://evilslack.com/link", false, false},           // suffix without the dot
		{"wss://slack.com.evil.example/link", false, false},  // slack.com is not the registrable domain
		{"wss://wss-primary.slack.com.evil.example/x", false, false},
		{"wss://wss-primary.slack.com:8443/link", false, false},
		{"wss://user:pw@wss-primary.slack.com/link", false, false},
		{"wss://wss-primary.slack.com./link", false, false},
		{"wss://127.0.0.1/link", false, false},
		{"ws://127.0.0.1:1234/ws?ticket=x", false, false}, // loopback only with the seam
		{"ws://127.0.0.1:1234/ws?ticket=x", true, true},
		{"wss://localhost:1234/ws", true, true},
		{"ws://[::1]:1234/ws", true, true},
		{"ws://example.com/ws", true, false},
		{"ws://127.0.0.1.evil.example/ws", true, false},
		{"http://127.0.0.1:1234/ws", true, false}, // the seam covers ws/wss only
		{"wss://wss-primary.slack.com/link#frag", false, false},
		{"", false, false},
		{"://bad", false, false},
		{"wss:///nohost", false, false},
	}
	for _, tc := range tests {
		err := ValidateSocketURL(tc.url, tc.loopback)
		if (err == nil) != tc.ok {
			t.Errorf("ValidateSocketURL(%q, %v) = %v, want ok=%v", tc.url, tc.loopback, err, tc.ok)
		}
	}
}

func appAPI(srv *slacktest.Server, token string, loopback bool) *API {
	opts := []Option{WithBaseURL(srv.URL())}
	if loopback {
		opts = append(opts, WithLoopbackSocket())
	}
	return NewAPI(token, opts...)
}

func TestOpenConnection(t *testing.T) {
	srv := slacktest.New(t)
	got, err := appAPI(srv, slacktest.AppToken, true).OpenConnection(context.Background())
	if err != nil || got != srv.WSURL() {
		t.Fatalf("got %q, %v", got, err)
	}
	if c := srv.Calls("apps.connections.open"); len(c) != 1 || c[0].Auth != "Bearer "+slacktest.AppToken {
		t.Errorf("calls: %+v", c)
	}
	// The loopback socket URL is refused without the test seam.
	if _, err := appAPI(srv, slacktest.AppToken, false).OpenConnection(context.Background()); err == nil ||
		!strings.Contains(err.Error(), "refusing to connect") {
		t.Errorf("loopback URL accepted without the seam: %v", err)
	}
	// A spoofed response pointing elsewhere is refused whatever the seam.
	srv.OpenURL = "wss://attacker.example/ws?ticket=x"
	if _, err := appAPI(srv, slacktest.AppToken, true).OpenConnection(context.Background()); err == nil {
		t.Error("foreign socket URL accepted")
	}
	srv.OpenURL = ""
	// Error codes reach the caller typed.
	for _, tc := range []struct{ token, code string }{
		{slacktest.BotToken, "not_allowed_token_type"},
		{"xapp-wrong", "invalid_auth"},
	} {
		_, err := appAPI(srv, tc.token, true).OpenConnection(context.Background())
		var ae *APIError
		if !errors.As(err, &ae) || ae.Code != tc.code {
			t.Errorf("token %q: %v, want code %s", tc.token, err, tc.code)
		}
		if err != nil && strings.Contains(err.Error(), tc.token) {
			t.Errorf("error leaks the token: %v", err)
		}
	}
	srv.OpenError = "missing_scope"
	if _, err := appAPI(srv, slacktest.AppToken, true).OpenConnection(context.Background()); err == nil || !strings.Contains(err.Error(), "missing_scope") {
		t.Errorf("err: %v", err)
	}
}

func TestParseTap(t *testing.T) {
	good := `{"type":"block_actions","user":{"id":"U1"},"channel":{"id":"C1"},"container":{"message_ts":"1.2"},"message":{"ts":"1.2"},"actions":[{"action_id":"hb:abcdef:a","value":"hb:abcdef:a"}]}`
	tap, ok := parseTap([]byte(good))
	if !ok || tap != (Tap{UserID: "U1", ChannelID: "C1", MessageTS: "1.2", ActionID: "hb:abcdef:a", Value: "hb:abcdef:a"}) {
		t.Errorf("%+v %v", tap, ok)
	}
	// Only the container timestamp.
	tap, _ = parseTap([]byte(strings.Replace(good, `"message":{"ts":"1.2"},`, "", 1)))
	if tap.MessageTS != "1.2" {
		t.Errorf("%+v", tap)
	}
	// Disagreeing timestamps name no message.
	tap, _ = parseTap([]byte(strings.Replace(good, `"message":{"ts":"1.2"}`, `"message":{"ts":"9.9"}`, 1)))
	if tap.MessageTS != "" {
		t.Errorf("disagreeing timestamps accepted: %+v", tap)
	}
	for _, bad := range []string{
		`{"type":"view_submission"}`,
		`{"type":"block_actions","actions":[]}`,
		`not json`,
		`{"type":"block_actions"}`,
	} {
		if _, ok := parseTap([]byte(bad)); ok {
			t.Errorf("%s parsed as a tap", bad)
		}
	}
}

type tapSink struct {
	mu   sync.Mutex
	taps []Tap
	ch   chan Tap
}

func newSink() *tapSink { return &tapSink{ch: make(chan Tap, 16)} }

func (s *tapSink) handle(_ context.Context, t Tap) {
	s.mu.Lock()
	s.taps = append(s.taps, t)
	s.mu.Unlock()
	s.ch <- t
}

func (s *tapSink) wait(t *testing.T) Tap {
	t.Helper()
	select {
	case tap := <-s.ch:
		return tap
	case <-time.After(5 * time.Second):
		t.Fatal("no tap delivered")
		return Tap{}
	}
}

func newSocket(srv *slacktest.Server, log *logx.Logger) *Socket {
	return &Socket{API: appAPI(srv, slacktest.AppToken, true), Log: log,
		MinBackoff: 10 * time.Millisecond, MaxBackoff: 50 * time.Millisecond}
}

func runSocket(t *testing.T, s *Socket, h func(context.Context, Tap)) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); s.Run(ctx, h) }()
	return func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("Run did not stop")
		}
	}
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestSocketDeliversTapAndAcksFirst(t *testing.T) {
	srv := slacktest.New(t)
	sink := newSink()
	// The handler holds the tap until the server has seen the ack: the ack
	// must not wait for processing.
	acked := make(chan struct{})
	var once sync.Once
	s := newSocket(srv, nil)
	stop := runSocket(t, s, func(ctx context.Context, tap Tap) {
		select {
		case <-acked:
		case <-time.After(3 * time.Second):
			t.Error("tap handled before the ack reached the server")
		}
		sink.handle(ctx, tap)
	})
	defer stop()
	waitFor(t, "connection", srv.Connected)
	srv.Tap(slacktest.Tap{User: "U1", Channel: "C1", TS: "1.2", ActionID: "hb:abcdef:a"})
	go func() {
		waitFor(t, "ack", func() bool { return len(srv.Acks()) > 0 })
		once.Do(func() { close(acked) })
	}()
	tap := sink.wait(t)
	if tap != (Tap{UserID: "U1", ChannelID: "C1", MessageTS: "1.2", ActionID: "hb:abcdef:a", Value: "hb:abcdef:a"}) {
		t.Errorf("tap: %+v", tap)
	}
	sent, acks := srv.SentEnvelopes(), srv.Acks()
	if len(sent) != 1 || len(acks) != 1 || acks[0].EnvelopeID != sent[0].EnvelopeID {
		t.Fatalf("sent %+v acks %+v", sent, acks)
	}
	if d := acks[0].At.Sub(sent[0].At); d > time.Second {
		t.Errorf("ack took %v, must be within 3s and prompt", d)
	}
}

func TestSocketAcksAndIgnoresOtherEnvelopes(t *testing.T) {
	srv := slacktest.New(t)
	srv.ExtraEnvelopes = []string{
		`{"envelope_id":"ev1","type":"events_api","payload":{"event":{"type":"app_mention"}}}`,
		`{"envelope_id":"sl1","type":"slash_commands","payload":{"command":"/x"}}`,
		`{"envelope_id":"vs1","type":"interactive","payload":{"type":"view_submission"}}`,
		`{"type":"something_new"}`,
		`garbage`,
	}
	sink := newSink()
	stop := runSocket(t, newSocket(srv, nil), sink.handle)
	defer stop()
	waitFor(t, "three acks", func() bool { return len(srv.Acks()) == 3 })
	srv.Tap(slacktest.Tap{User: "U1", Channel: "C1", TS: "1.2", ActionID: "hb:abcdef:d"})
	if tap := sink.wait(t); tap.ActionID != "hb:abcdef:d" {
		t.Errorf("tap: %+v", tap)
	}
	sink.mu.Lock()
	n := len(sink.taps)
	sink.mu.Unlock()
	if n != 1 {
		t.Errorf("non-button envelopes produced %d taps", n)
	}
}

func TestSocketReconnectsOnDisconnect(t *testing.T) {
	for _, reason := range []string{"refresh_requested", "warning"} {
		t.Run(reason, func(t *testing.T) {
			srv := slacktest.New(t)
			sink := newSink()
			stop := runSocket(t, newSocket(srv, nil), sink.handle)
			defer stop()
			waitFor(t, "first connection", srv.Connected)
			srv.Disconnect(reason)
			waitFor(t, "second connection", func() bool { return srv.Connections() == 2 && srv.Connected() })
			srv.Tap(slacktest.Tap{User: "U1", Channel: "C1", TS: "1.2", ActionID: "hb:abcdef:a"})
			sink.wait(t)
			if n := srv.Count("apps.connections.open"); n != 2 {
				t.Errorf("apps.connections.open called %d times", n)
			}
		})
	}
}

func TestSocketReconnectsWhenConnectionDrops(t *testing.T) {
	srv := slacktest.New(t)
	sink := newSink()
	stop := runSocket(t, newSocket(srv, nil), sink.handle)
	defer stop()
	waitFor(t, "connection", srv.Connected)
	srv.DropConnection()
	waitFor(t, "reconnect", func() bool { return srv.Connections() == 2 && srv.Connected() })
	srv.Tap(slacktest.Tap{User: "U1", Channel: "C1", TS: "1.2", ActionID: "hb:abcdef:a"})
	sink.wait(t)
}

func TestSocketBacksOffAfterLinkDisabledAndOpenFailures(t *testing.T) {
	srv := slacktest.New(t)
	srv.OpenError = "ratelimited"
	logPath := filepath.Join(t.TempDir(), "log")
	s := newSocket(srv, logx.New(logPath, true))
	s.MinBackoff, s.MaxBackoff = 40*time.Millisecond, 80*time.Millisecond
	stop := runSocket(t, s, newSink().handle)
	defer stop()
	time.Sleep(450 * time.Millisecond)
	n := srv.Count("apps.connections.open")
	// 40, 80, 80, ... ms between attempts: well under a busy loop, and several tries.
	if n < 3 || n > 12 {
		t.Errorf("apps.connections.open attempts in 450ms with 40-80ms backoff: %d", n)
	}
	srv.OpenError = ""
	waitFor(t, "recovery", srv.Connected)
	b, _ := os.ReadFile(logPath)
	if !strings.Contains(string(b), "ratelimited") {
		t.Errorf("failure not logged:\n%s", b)
	}
}

func TestSocketHelloTimeoutReconnects(t *testing.T) {
	srv := slacktest.New(t)
	srv.NoHello = true
	s := newSocket(srv, nil)
	s.HelloTimeout = 50 * time.Millisecond
	stop := runSocket(t, s, newSink().handle)
	defer stop()
	waitFor(t, "several attempts", func() bool { return srv.Connections() >= 2 })
}

func TestSocketPingsAndStopsOnCancel(t *testing.T) {
	srv := slacktest.New(t)
	s := newSocket(srv, nil)
	s.PingEvery = 20 * time.Millisecond
	stop := runSocket(t, s, newSink().handle)
	waitFor(t, "connection", srv.Connected)
	time.Sleep(120 * time.Millisecond) // several pings must not break the connection
	if srv.Connections() != 1 {
		t.Errorf("connections: %d", srv.Connections())
	}
	stop()
	waitFor(t, "close", func() bool { return !srv.Connected() })
}

func TestSocketDoesNotLeakSecretsInLogs(t *testing.T) {
	srv := slacktest.New(t)
	logPath := filepath.Join(t.TempDir(), "log")
	s := newSocket(srv, logx.New(logPath, true))
	s.HelloTimeout = 50 * time.Millisecond
	srv.NoHello = true
	stop := runSocket(t, s, newSink().handle)
	waitFor(t, "an attempt", func() bool { return srv.Connections() >= 1 })
	time.Sleep(150 * time.Millisecond)
	stop()
	b, _ := os.ReadFile(logPath)
	for _, secret := range []string{slacktest.AppToken, "TICKETSECRET", "xapp-"} {
		if strings.Contains(string(b), secret) {
			t.Errorf("log contains %q:\n%s", secret, b)
		}
	}
	if len(b) == 0 {
		t.Error("nothing logged")
	}
}

func TestSocketRefusesForeignURLWithoutConnecting(t *testing.T) {
	srv := slacktest.New(t)
	srv.OpenURL = "wss://attacker.example/ws?ticket=x"
	var handled atomic.Int32
	stop := runSocket(t, newSocket(srv, nil), func(context.Context, Tap) { handled.Add(1) })
	time.Sleep(100 * time.Millisecond)
	stop()
	if srv.Connections() != 0 || srv.Count("apps.connections.open") == 0 {
		t.Errorf("connections %d", srv.Connections())
	}
}

func TestSocketRecoverLogSwallowsPanic(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "log")
	s := &Socket{Log: logx.New(logPath, true)}
	func() {
		defer s.recoverLog("in the test")
		panic("boom")
	}()
	b, _ := os.ReadFile(logPath)
	if !strings.Contains(string(b), "panic in the test") {
		t.Errorf("log: %s", b)
	}
}

func TestSocketMarksRedeliveredTaps(t *testing.T) {
	srv := slacktest.New(t)
	sink := newSink()
	stop := runSocket(t, newSocket(srv, nil), sink.handle)
	defer stop()
	waitFor(t, "connection", srv.Connected)
	srv.Tap(slacktest.Tap{User: "U1", Channel: "C1", TS: "1.2", ActionID: "hb:abcdef:a"})
	if tap := sink.wait(t); tap.Retry {
		t.Error("first delivery marked as retry")
	}
	srv.Tap(slacktest.Tap{User: "U1", Channel: "C1", TS: "1.2", ActionID: "hb:abcdef:a", RetryAttempt: 1})
	if tap := sink.wait(t); !tap.Retry {
		t.Error("redelivery not marked as retry")
	}
}

func TestSocketDropsTapsWhenHandlersAreBusyButKeepsAcking(t *testing.T) {
	srv := slacktest.New(t)
	release := make(chan struct{})
	var started atomic.Int32
	stop := runSocket(t, newSocket(srv, nil), func(ctx context.Context, _ Tap) {
		started.Add(1)
		<-release
	})
	defer func() { close(release); stop() }()
	waitFor(t, "connection", srv.Connected)
	total := maxHandlers + 5
	for i := 0; i < total; i++ {
		srv.Tap(slacktest.Tap{User: "U1", Channel: "C1", TS: "1.2", ActionID: "hb:abcdef:a"})
	}
	waitFor(t, "every envelope acked", func() bool { return len(srv.Acks()) == total })
	if n := int(started.Load()); n > maxHandlers {
		t.Errorf("%d handlers ran at once, limit %d", n, maxHandlers)
	}
}

type replySink struct {
	mu   sync.Mutex
	got  []ThreadReply
	seen chan struct{}
}

func (r *replySink) on(_ context.Context, tr ThreadReply) {
	r.mu.Lock()
	r.got = append(r.got, tr)
	r.mu.Unlock()
	select {
	case r.seen <- struct{}{}:
	default:
	}
}

func TestSocketThreadReply(t *testing.T) {
	srv := slacktest.New(t)
	sink := &replySink{seen: make(chan struct{}, 8)}
	s := newSocket(srv, nil)
	s.OnReply = sink.on
	stop := runSocket(t, s, newSink().handle)
	defer stop()
	waitFor(t, "connection", srv.Connected)

	srv.Message(slacktest.Message{User: "U1", Channel: "C1", ThreadTS: "1.1", TS: "1.5",
		Text: "a&lt;b &amp; c <@U1> <https://x|label>"})
	select {
	case <-sink.seen:
	case <-time.After(5 * time.Second):
		t.Fatal("OnReply not called")
	}
	want := ThreadReply{UserID: "U1", ChannelID: "C1", ThreadTS: "1.1", TS: "1.5", Text: "a<b & c @U1 label"}
	sink.mu.Lock()
	if len(sink.got) != 1 || sink.got[0] != want {
		t.Fatalf("got %+v, want %+v", sink.got, want)
	}
	sink.mu.Unlock()

	// All of these are acked and ignored.
	srv.Message(slacktest.Message{User: "U1", Channel: "C1", ThreadTS: "1.1", TS: "1.6", Text: "bot", BotID: "B1"})
	srv.Message(slacktest.Message{User: "U1", Channel: "C1", TS: "1.7", Text: "no thread"})
	srv.Message(slacktest.Message{User: "U1", Channel: "C1", ThreadTS: "1.1", TS: "1.8", Text: "edited", Subtype: "message_changed"})
	srv.Message(slacktest.Message{User: "U1", Channel: "C1", ThreadTS: "1.1", TS: "1.9", Text: "retry", RetryAttempt: 1})
	waitFor(t, "four more acks", func() bool { return len(srv.Acks()) == 5 })
	srv.Message(slacktest.Message{User: "U1", Channel: "C1", ThreadTS: "1.1", TS: "2.0", Text: "also to channel", Subtype: "thread_broadcast"})
	select {
	case <-sink.seen:
	case <-time.After(5 * time.Second):
		t.Fatal("thread_broadcast not delivered")
	}
	time.Sleep(50 * time.Millisecond)
	sink.mu.Lock()
	defer sink.mu.Unlock()
	if len(sink.got) != 2 || sink.got[1].TS != "2.0" {
		t.Errorf("ignored messages reached OnReply: %+v", sink.got)
	}
}

func TestDecodeText(t *testing.T) {
	for in, want := range map[string]string{
		"<https://x>":              "https://x",
		"<mailto:a@b|a@b>":         "a@b",
		"<mailto:a@b>":             "mailto:a@b",
		"<https://x|>":             "https://x",
		"<https://x|a b>":          "a b",
		"<@U123|bob> hi":           "@U123 hi",
		"<#C1|general>":            "<#C1|general>",
		"&amp;lt;":                 "&lt;",
		"plain":                    "plain",
		"<unterminated &gt; &amp;": "<unterminated > &",
	} {
		if got := decodeText(in); got != want {
			t.Errorf("decodeText(%q) = %q, want %q", in, got, want)
		}
	}
}
