package slack

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/robbydf/claude-hookbell/internal/httpx"
	"github.com/robbydf/claude-hookbell/internal/logx"
)

// Socket Mode limits and timings.
const (
	// maxEnvelope bounds one received message. A block_actions payload carries
	// the whole message it belongs to, so the library default of 32 KiB is
	// too small.
	maxEnvelope = 1 << 20
	// ackTimeout bounds the acknowledgement of an envelope; Slack requires it
	// within 3 seconds.
	ackTimeout = 2500 * time.Millisecond
	// maxHandlers bounds the taps being processed at once.
	maxHandlers = 32
	// maxReplyHandlers bounds the thread replies being processed at once, so
	// thread chatter cannot crowd out taps.
	maxReplyHandlers = 8
)

// ValidateSocketURL checks the URL apps.connections.open returned before
// anything connects to it: a spoofed response must not make hookbell open a
// connection elsewhere. Only wss URLs under slack.com are accepted (for
// example wss-primary.slack.com), and, when allowLoopback is set (the test
// seam), ws or wss URLs on a loopback host.
func ValidateSocketURL(raw string, allowLoopback bool) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.Fragment != "" {
		return errors.New("slack: the Socket Mode URL is not acceptable")
	}
	if allowLoopback && (u.Scheme == "ws" || u.Scheme == "wss") {
		hu := *u
		hu.Scheme = map[string]string{"ws": "http", "wss": "https"}[u.Scheme]
		if httpx.LoopbackBaseURL(hu.String()) {
			return nil
		}
	}
	host := strings.ToLower(u.Hostname())
	if u.Scheme == "wss" && (host == "slack.com" || strings.HasSuffix(host, ".slack.com")) &&
		(u.Port() == "" || u.Port() == "443") {
		return nil
	}
	return errors.New("slack: the Socket Mode URL is not a wss URL under slack.com; refusing to connect")
}

// OpenConnection calls apps.connections.open with the app-level token (the
// API's Token) and returns the validated WebSocket URL. It never connects.
func (a *API) OpenConnection(ctx context.Context) (string, error) {
	out, err := a.call(ctx, "apps.connections.open", map[string]any{})
	if err != nil {
		return "", err
	}
	u := str(out, "url")
	if u == "" {
		return "", errors.New("slack apps.connections.open: no url in response")
	}
	if err := ValidateSocketURL(u, a.loopbackSocket); err != nil {
		return "", err
	}
	return u, nil
}

// Tap is one button press delivered over Socket Mode.
type Tap struct {
	UserID    string
	ChannelID string
	MessageTS string // timestamp of the message the button belongs to
	ActionID  string
	Value     string
	// Retry is set for an envelope Slack redelivered (retry_attempt > 0).
	Retry bool
}

type envelope struct {
	Type         string          `json:"type"`
	EnvelopeID   string          `json:"envelope_id"`
	Reason       string          `json:"reason"`
	RetryAttempt int             `json:"retry_attempt"`
	Payload      json.RawMessage `json:"payload"`
}

type interactivePayload struct {
	Type string `json:"type"`
	User struct {
		ID string `json:"id"`
	} `json:"user"`
	Channel struct {
		ID string `json:"id"`
	} `json:"channel"`
	Container struct {
		MessageTS string `json:"message_ts"`
	} `json:"container"`
	Message struct {
		TS string `json:"ts"`
	} `json:"message"`
	Actions []struct {
		ActionID string `json:"action_id"`
		Value    string `json:"value"`
	} `json:"actions"`
}

// parseTap extracts the button press of a block_actions payload. ok is false
// for anything else. A payload whose container and message timestamps differ
// is not trusted to name a message and gets an empty MessageTS, which the
// dispatcher refuses.
func parseTap(raw json.RawMessage) (Tap, bool) {
	var p interactivePayload
	if json.Unmarshal(raw, &p) != nil || p.Type != "block_actions" || len(p.Actions) == 0 {
		return Tap{}, false
	}
	ts := p.Container.MessageTS
	if ts == "" {
		ts = p.Message.TS
	}
	if p.Message.TS != "" && p.Message.TS != ts {
		ts = ""
	}
	return Tap{UserID: p.User.ID, ChannelID: p.Channel.ID, MessageTS: ts,
		ActionID: p.Actions[0].ActionID, Value: p.Actions[0].Value}, true
}

// ThreadReply is a message posted in a thread, delivered over Socket Mode.
// Text is decoded from Slack's wire format (see decodeText).
type ThreadReply struct {
	UserID, ChannelID, ThreadTS, TS, Text string
}

type messageEvent struct {
	Event struct {
		Type     string `json:"type"`
		User     string `json:"user"`
		Channel  string `json:"channel"`
		Text     string `json:"text"`
		TS       string `json:"ts"`
		ThreadTS string `json:"thread_ts"`
		Subtype  string `json:"subtype"`
		BotID    string `json:"bot_id"`
	} `json:"event"`
}

// parseThreadReply extracts a human thread message from an events_api
// payload; ok is false for anything else (other events, bot messages, edits
// and other subtypes, messages outside a thread).
func parseThreadReply(raw json.RawMessage) (ThreadReply, bool) {
	var p messageEvent
	if json.Unmarshal(raw, &p) != nil {
		return ThreadReply{}, false
	}
	e := p.Event
	if e.Type != "message" || (e.Subtype != "" && e.Subtype != "thread_broadcast") || e.BotID != "" || e.ThreadTS == "" {
		return ThreadReply{}, false
	}
	return ThreadReply{UserID: e.User, ChannelID: e.Channel, ThreadTS: e.ThreadTS, TS: e.TS, Text: decodeText(e.Text)}, true
}

// decodeText undoes Slack's wire encoding of untrusted message text and
// nothing more: &amp; &lt; &gt; are unescaped, <@U…> becomes @U…, <url|label>
// becomes label and <url> becomes url. Any other <...> token is kept as is.
func decodeText(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); {
		switch s[i] {
		case '<':
			if end := strings.IndexByte(s[i:], '>'); end > 0 {
				if rep, ok := decodeToken(s[i+1 : i+end]); ok {
					b.WriteString(rep)
					i += end + 1
					continue
				}
			}
		case '&':
			for _, e := range [...][2]string{{"&amp;", "&"}, {"&lt;", "<"}, {"&gt;", ">"}} {
				if strings.HasPrefix(s[i:], e[0]) {
					b.WriteString(e[1])
					i += len(e[0])
					goto next
				}
			}
		}
		b.WriteByte(s[i])
		i++
	next:
	}
	return b.String()
}

var entityDecoder = strings.NewReplacer("&lt;", "<", "&gt;", ">", "&amp;", "&")

func decodeToken(inner string) (string, bool) {
	target, label, hasLabel := strings.Cut(inner, "|")
	switch {
	case strings.HasPrefix(target, "@U") || strings.HasPrefix(target, "@W"):
		return target, true
	case strings.HasPrefix(target, "http://") || strings.HasPrefix(target, "https://") || strings.HasPrefix(target, "mailto:"):
		if hasLabel && label != "" {
			return entityDecoder.Replace(label), true
		}
		return entityDecoder.Replace(target), true
	}
	return "", false
}

// Socket keeps a Socket Mode connection open and delivers button presses.
type Socket struct {
	API  *API         // authenticated with the app-level token
	HTTP *http.Client // dials through the same client as the API (proxy, CA bundle)
	Log  *logx.Logger

	MinBackoff   time.Duration // first wait before reconnecting (default 1s)
	MaxBackoff   time.Duration // longest wait (default 30s)
	HelloTimeout time.Duration // wait for the hello message (default 15s)
	PingEvery    time.Duration // keep-alive ping interval (default 30s; 0 = default)
	PingTimeout  time.Duration // default 10s
	// OnReply, when set, receives each human message posted in a thread
	// (events_api message events). It runs concurrently, like the tap handler.
	OnReply func(ctx context.Context, r ThreadReply)
	// OnConnect, when set, is called after each hello (tests).
	OnConnect func()
}

func (s *Socket) durations() (minB, maxB, hello, ping, pingTO time.Duration) {
	d := func(v, def time.Duration) time.Duration {
		if v > 0 {
			return v
		}
		return def
	}
	return d(s.MinBackoff, time.Second), d(s.MaxBackoff, 30*time.Second), d(s.HelloTimeout, 15*time.Second),
		d(s.PingEvery, 30*time.Second), d(s.PingTimeout, 10*time.Second)
}

// Run holds the connection until ctx is cancelled, reconnecting with backoff
// whenever it drops or Slack asks for a new one. Every interactive envelope is
// acknowledged at once, before handle (which runs concurrently) sees it.
func (s *Socket) Run(ctx context.Context, handle func(ctx context.Context, t Tap)) {
	minB, maxB, _, _, _ := s.durations()
	var wg sync.WaitGroup
	defer wg.Wait()
	sem := make(chan struct{}, maxHandlers)
	rsem := make(chan struct{}, maxReplyHandlers)
	delay := minB
	for ctx.Err() == nil {
		hello, wait, err := s.session(ctx, &wg, sem, rsem, handle)
		if ctx.Err() != nil {
			return
		}
		if hello {
			delay = minB
		}
		if err != nil {
			s.Log.Error("slack socket", "err", cleanSocketErr(err, s.API.Token))
		}
		d := delay
		if wait > 0 {
			d = wait
		}
		sleepCtx(ctx, d)
		if wait == 0 {
			if delay *= 2; delay > maxB {
				delay = maxB
			}
		}
	}
}

func sleepCtx(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

func cleanSocketErr(err error, secrets ...string) string {
	var ue *url.Error
	if errors.As(err, &ue) {
		secrets = append(secrets, ue.URL)
		err = ue.Err
	}
	return logx.Redact(err.Error(), secrets...)
}

// session opens one connection and serves it until it ends. hello reports
// whether the connection was established; wait overrides the reconnect delay
// (a requested refresh reconnects at once).
func (s *Socket) session(ctx context.Context, wg *sync.WaitGroup, sem, rsem chan struct{}, handle func(context.Context, Tap)) (hello bool, wait time.Duration, err error) {
	_, _, helloTO, pingEvery, pingTO := s.durations()
	octx, cancel := context.WithTimeout(ctx, 15*time.Second)
	wsURL, err := s.API.OpenConnection(octx)
	cancel()
	if err != nil {
		return false, 0, err
	}
	conn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPClient: s.HTTP})
	if err != nil {
		return false, 0, errors.New("dial: " + cleanSocketErr(err, wsURL))
	}
	defer func() { _ = conn.CloseNow() }()
	conn.SetReadLimit(maxEnvelope)

	sctx, scancel := context.WithCancel(ctx)
	defer scancel()

	read := func(rctx context.Context) (envelope, error) {
		_, data, err := conn.Read(rctx)
		if err != nil {
			return envelope{}, err
		}
		var env envelope
		if json.Unmarshal(data, &env) != nil {
			return envelope{}, nil // not an envelope; ignore
		}
		return env, nil
	}
	hctx, hcancel := context.WithTimeout(sctx, helloTO)
	for {
		env, rerr := read(hctx)
		if rerr != nil {
			hcancel()
			return false, 0, errors.New("waiting for hello: " + cleanSocketErr(rerr, wsURL))
		}
		if env.Type == "hello" {
			break
		}
		if env.Type == "disconnect" {
			hcancel()
			return false, 0, errors.New("disconnected before hello: " + env.Reason)
		}
	}
	hcancel()
	hello = true
	s.Log.Debug("slack socket connected")
	if s.OnConnect != nil {
		s.OnConnect()
	}

	// A half-open connection never errors on its own; ping to find out.
	go func() {
		// A panic must never take the hook process down (exit 2 denies the tool).
		defer s.recoverLog("in the socket ping loop")
		t := time.NewTicker(pingEvery)
		defer t.Stop()
		for {
			select {
			case <-sctx.Done():
				return
			case <-t.C:
				pctx, pc := context.WithTimeout(sctx, pingTO)
				perr := conn.Ping(pctx)
				pc()
				if perr != nil {
					_ = conn.CloseNow()
					return
				}
			}
		}
	}()

	for {
		env, rerr := read(sctx)
		if rerr != nil {
			if ctx.Err() != nil {
				return hello, 0, nil
			}
			return hello, 0, errors.New("read: " + cleanSocketErr(rerr, wsURL))
		}
		// Acknowledge first (within 3 seconds), whatever the envelope is.
		if env.EnvelopeID != "" {
			actx, ac := context.WithTimeout(sctx, ackTimeout)
			aerr := conn.Write(actx, websocket.MessageText, mustJSON(map[string]string{"envelope_id": env.EnvelopeID}))
			ac()
			if aerr != nil {
				return hello, 0, errors.New("ack: " + cleanSocketErr(aerr, wsURL))
			}
		}
		switch env.Type {
		case "disconnect":
			s.Log.Info("slack socket: server asked to reconnect", "reason", env.Reason)
			if env.Reason == "link_disabled" {
				return hello, 0, errors.New("slack closed the link (link_disabled)")
			}
			return hello, time.Millisecond, nil
		case "interactive":
			tap, ok := parseTap(env.Payload)
			if !ok {
				continue
			}
			tap.Retry = env.RetryAttempt > 0
			s.dispatch(wg, sem, "handling a tap", "slack socket: too many taps in flight; dropping one", tap.UserID, func() { handle(ctx, tap) })
		case "events_api":
			if env.RetryAttempt > 0 || s.OnReply == nil {
				continue
			}
			rep, ok := parseThreadReply(env.Payload)
			if !ok {
				continue
			}
			s.dispatch(wg, rsem, "handling a thread reply", "slack socket: too many thread replies in flight; dropping one", rep.UserID, func() { s.OnReply(ctx, rep) })
		}
	}
}

// dispatch runs f in a bounded goroutine, dropping it when maxHandlers are
// already busy.
func (s *Socket) dispatch(wg *sync.WaitGroup, sem chan struct{}, what, dropMsg, user string, f func()) {
	select {
	case sem <- struct{}{}:
	default:
		s.Log.Error(dropMsg, "user", user)
		return
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer func() { <-sem }()
		defer s.recoverLog(what)
		f()
	}()
}

// recoverLog is deferred at the top of every goroutine: a panic is logged and
// swallowed instead of ending the process.
func (s *Socket) recoverLog(what string) {
	if r := recover(); r != nil {
		s.Log.Error("panic "+what, "panic", fmt.Sprint(r))
	}
}

func mustJSON(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}
