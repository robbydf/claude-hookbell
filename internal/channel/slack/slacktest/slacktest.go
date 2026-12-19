// Package slacktest is a fake Slack for tests: the Web API methods hookbell
// uses plus a Socket Mode WebSocket endpoint, on a loopback httptest server.
// It is not linked into the hookbell binary.
package slacktest

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// AppToken is the app-level token the server accepts.
const AppToken = "xapp-1-A0TEST-123456-secretvalue"

// BotToken is the bot token the server accepts.
const BotToken = "xoxb-test-token-123456"

// Call is one recorded Web API call.
type Call struct {
	Method string
	Auth   string // Authorization header
	Body   map[string]any
}

// Ack is a recorded acknowledgement of an envelope.
type Ack struct {
	EnvelopeID string
	At         time.Time
}

// Sent is an envelope sent to a connection.
type Sent struct {
	EnvelopeID string
	At         time.Time
}

// Tap describes a button press to deliver.
type Tap struct {
	User, Channel, TS, ActionID string
	// Value defaults to ActionID.
	Value string
	// RetryAttempt, when positive, is sent as the envelope's retry_attempt.
	RetryAttempt int
	// MessageTS, when set, is sent as message.ts while container.message_ts is TS.
	MessageTS string
}

// Message describes a channel message event to deliver as an events_api envelope.
type Message struct {
	User, Channel, ThreadTS, TS, Text string
	// Subtype and BotID, when set, are sent on the event.
	Subtype, BotID string
	// RetryAttempt, when positive, is sent as the envelope's retry_attempt.
	RetryAttempt int
}

// Server is the fake.
type Server struct {
	srv *httptest.Server

	mu      sync.Mutex
	calls   []Call
	nextTS  int
	pending []Tap
	pendMsg []Message
	conn    *websocket.Conn
	conns   int
	acks    []Ack
	sent    []Sent
	envSeq  int
	wake    chan struct{}

	// OpenError, when set, is the error code apps.connections.open returns.
	OpenError string
	// OpenURL, when set, replaces the WebSocket URL apps.connections.open returns.
	OpenURL string
	// HelloDelay delays the hello message (set before use).
	HelloDelay time.Duration
	// NoHello makes the server accept connections but never say hello.
	NoHello bool
	// ChannelOverride, when set, is the channel ID chat.postMessage reports.
	ChannelOverride string
	// OnPost, when set, runs after a chat.postMessage was recorded; it may
	// call Tap.
	OnPost func(channel, ts string, blocks []any)
	// APIError makes the named Web API method fail with the code.
	APIError map[string]string
	// APIErrorSeq makes the next calls of a method fail with the codes in
	// order (one per call; an empty code lets that call succeed), before
	// APIError applies.
	APIErrorSeq map[string][]string
	// Scopes is the X-OAuth-Scopes header of every Web API response (default:
	// the four history scopes plus chat:write and im:write; empty = no header).
	Scopes string
	// ExtraEnvelopes are sent to every new connection after hello.
	ExtraEnvelopes []string
}

// New starts the fake and stops it with the test.
func New(t testing.TB) *Server {
	t.Helper()
	s := &Server{wake: make(chan struct{}, 1), APIError: map[string]string{}, APIErrorSeq: map[string][]string{},
		Scopes: "chat:write,im:write,channels:history,groups:history,im:history,mpim:history"}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/", s.api)
	mux.HandleFunc("/ws", s.ws)
	s.srv = httptest.NewServer(mux)
	t.Cleanup(s.Close)
	return s
}

// Close stops the server.
func (s *Server) Close() {
	s.mu.Lock()
	if s.conn != nil {
		_ = s.conn.CloseNow()
	}
	s.mu.Unlock()
	s.srv.Close()
}

// URL is the Web API base URL (for HOOKBELL_SLACK_API_URL).
func (s *Server) URL() string { return s.srv.URL + "/api" }

// WSURL is the Socket Mode URL.
func (s *Server) WSURL() string {
	return "ws" + strings.TrimPrefix(s.srv.URL, "http") + "/ws?ticket=TICKETSECRET&app_id=A0TEST"
}

func (s *Server) api(w http.ResponseWriter, r *http.Request) {
	method := strings.TrimPrefix(r.URL.Path, "/api/")
	b, _ := io.ReadAll(r.Body)
	var body map[string]any
	_ = json.Unmarshal(b, &body)
	auth := r.Header.Get("Authorization")
	s.mu.Lock()
	s.calls = append(s.calls, Call{Method: method, Auth: auth, Body: body})
	apiErr := s.APIError[method]
	if seq := s.APIErrorSeq[method]; len(seq) > 0 {
		apiErr = seq[0]
		s.APIErrorSeq[method] = seq[1:]
	}
	openErr := s.OpenError
	openURL := s.OpenURL
	chOver := s.ChannelOverride
	onPost := s.OnPost
	scopes := s.Scopes
	s.mu.Unlock()
	if scopes != "" {
		w.Header().Set("X-OAuth-Scopes", scopes)
	}
	reply := func(v map[string]any) {
		v["ok"] = true
		out, _ := json.Marshal(v)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(out)
	}
	fail := func(code string) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":false,"error":"`+code+`"}`)
	}
	if apiErr != "" {
		fail(apiErr)
		return
	}
	if method != "apps.connections.open" && auth != "Bearer "+BotToken {
		fail("invalid_auth")
		return
	}
	switch method {
	case "apps.connections.open":
		if auth != "Bearer "+AppToken {
			if strings.HasPrefix(auth, "Bearer xoxb-") {
				fail("not_allowed_token_type")
			} else {
				fail("invalid_auth")
			}
			return
		}
		if openErr != "" {
			fail(openErr)
			return
		}
		u := s.WSURL()
		if openURL != "" {
			u = openURL
		}
		reply(map[string]any{"url": u})
	case "chat.postMessage":
		s.mu.Lock()
		s.nextTS++
		ts := fmt.Sprintf("1700000000.%06d", s.nextTS)
		s.mu.Unlock()
		ch, _ := body["channel"].(string)
		if chOver != "" {
			ch = chOver
		}
		blocks, _ := body["blocks"].([]any)
		reply(map[string]any{"channel": ch, "ts": ts})
		if onPost != nil {
			onPost(ch, ts, blocks)
		}
	case "auth.test":
		reply(map[string]any{"user_id": "UBOT", "team": "Acme Team"})
	case "conversations.open":
		reply(map[string]any{"channel": map[string]any{"id": "D99"}})
	default:
		reply(map[string]any{})
	}
}

// Calls returns the recorded calls of a method.
func (s *Server) Calls(method string) []Call {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Call
	for _, c := range s.calls {
		if c.Method == method {
			out = append(out, c)
		}
	}
	return out
}

// Count is the number of calls of a method.
func (s *Server) Count(method string) int { return len(s.Calls(method)) }

// Connections is the number of WebSocket connections accepted so far.
func (s *Server) Connections() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.conns
}

// Connected reports whether a connection is currently open and said hello.
func (s *Server) Connected() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.conn != nil
}

// Acks returns the recorded acknowledgements.
func (s *Server) Acks() []Ack {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Ack(nil), s.acks...)
}

// SentEnvelopes returns the envelopes that were sent.
func (s *Server) SentEnvelopes() []Sent {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Sent(nil), s.sent...)
}

// Tap queues a button press; it is delivered as soon as a connection is open.
func (s *Server) Tap(t Tap) {
	s.mu.Lock()
	s.pending = append(s.pending, t)
	s.mu.Unlock()
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// Message queues a channel message event; it is delivered as soon as a
// connection is open.
func (s *Server) Message(m Message) {
	s.mu.Lock()
	s.pendMsg = append(s.pendMsg, m)
	s.mu.Unlock()
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// Send delivers a raw message to the current connection (and reports whether
// there was one).
func (s *Server) Send(raw string) bool {
	s.mu.Lock()
	c := s.conn
	s.mu.Unlock()
	if c == nil {
		return false
	}
	return write(c, []byte(raw)) == nil
}

func write(c *websocket.Conn, data []byte) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return c.Write(ctx, websocket.MessageText, data)
}

// Disconnect sends a disconnect message with the reason and closes the connection.
func (s *Server) Disconnect(reason string) {
	s.mu.Lock()
	c := s.conn
	s.mu.Unlock()
	if c == nil {
		return
	}
	_ = write(c, []byte(`{"type":"disconnect","reason":"`+reason+`"}`))
	_ = c.Close(websocket.StatusNormalClosure, "bye")
}

// DropConnection closes the connection abruptly.
func (s *Server) DropConnection() {
	s.mu.Lock()
	c := s.conn
	s.mu.Unlock()
	if c != nil {
		_ = c.CloseNow()
	}
}

func (s *Server) ws(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("ticket") != "TICKETSECRET" {
		http.Error(w, "bad ticket", http.StatusForbidden)
		return
	}
	c, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	c.SetReadLimit(1 << 20)
	ctx := r.Context()
	s.mu.Lock()
	s.conns++
	s.mu.Unlock()
	defer func() { _ = c.CloseNow() }()
	if s.NoHello {
		<-ctx.Done()
		return
	}
	if s.HelloDelay > 0 {
		time.Sleep(s.HelloDelay)
	}
	if err := c.Write(ctx, websocket.MessageText, []byte(`{"type":"hello","num_connections":1,"connection_info":{"app_id":"A0TEST"}}`)); err != nil {
		return
	}
	for _, e := range s.ExtraEnvelopes {
		_ = c.Write(ctx, websocket.MessageText, []byte(e))
	}
	s.mu.Lock()
	s.conn = c
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		if s.conn == c {
			s.conn = nil
		}
		s.mu.Unlock()
	}()

	// Reader: record acks.
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		for {
			_, data, err := c.Read(ctx)
			if err != nil {
				return
			}
			var m struct {
				EnvelopeID string `json:"envelope_id"`
			}
			if json.Unmarshal(data, &m) == nil && m.EnvelopeID != "" {
				s.mu.Lock()
				s.acks = append(s.acks, Ack{m.EnvelopeID, time.Now()})
				s.mu.Unlock()
			}
		}
	}()
	// Writer: deliver queued taps.
	for {
		s.mu.Lock()
		var t *Tap
		var m *Message
		if len(s.pendMsg) > 0 {
			m = &s.pendMsg[0]
			s.pendMsg = s.pendMsg[1:]
		} else if len(s.pending) > 0 {
			t = &s.pending[0]
			s.pending = s.pending[1:]
		}
		s.mu.Unlock()
		if m != nil {
			if err := s.deliverMessage(c, *m); err != nil {
				return
			}
			continue
		}
		if t != nil {
			if err := s.deliver(c, *t); err != nil {
				return
			}
			continue
		}
		select {
		case <-readDone:
			return
		case <-ctx.Done():
			return
		case <-s.wake:
		}
	}
}

func (s *Server) deliver(c *websocket.Conn, t Tap) error {
	s.mu.Lock()
	s.envSeq++
	id := "env-" + strconv.Itoa(s.envSeq)
	s.mu.Unlock()
	val := t.Value
	if val == "" {
		val = t.ActionID
	}
	mts := t.MessageTS
	if mts == "" {
		mts = t.TS
	}
	env := map[string]any{
		"envelope_id": id, "type": "interactive", "accepts_response_payload": false,
		"payload": map[string]any{
			"type":      "block_actions",
			"user":      map[string]any{"id": t.User, "username": "someone"},
			"channel":   map[string]any{"id": t.Channel},
			"container": map[string]any{"type": "message", "message_ts": t.TS, "channel_id": t.Channel},
			"message":   map[string]any{"ts": mts, "blocks": []any{}},
			"actions":   []any{map[string]any{"action_id": t.ActionID, "value": val, "type": "button"}},
		},
	}
	if t.RetryAttempt > 0 {
		env["retry_attempt"] = t.RetryAttempt
		env["retry_reason"] = "timeout"
	}
	b, _ := json.Marshal(env)
	s.mu.Lock()
	s.sent = append(s.sent, Sent{id, time.Now()})
	s.mu.Unlock()
	return write(c, b)
}

func (s *Server) deliverMessage(c *websocket.Conn, m Message) error {
	s.mu.Lock()
	s.envSeq++
	id := "env-" + strconv.Itoa(s.envSeq)
	s.sent = append(s.sent, Sent{id, time.Now()})
	s.mu.Unlock()
	ev := map[string]any{"type": "message", "user": m.User, "channel": m.Channel, "ts": m.TS, "text": m.Text}
	if m.ThreadTS != "" {
		ev["thread_ts"] = m.ThreadTS
	}
	if m.Subtype != "" {
		ev["subtype"] = m.Subtype
	}
	if m.BotID != "" {
		ev["bot_id"] = m.BotID
	}
	env := map[string]any{
		"envelope_id": id, "type": "events_api", "accepts_response_payload": false,
		"payload": map[string]any{"type": "event_callback", "event": ev},
	}
	if m.RetryAttempt > 0 {
		env["retry_attempt"] = m.RetryAttempt
		env["retry_reason"] = "timeout"
	}
	b, _ := json.Marshal(env)
	return write(c, b)
}
