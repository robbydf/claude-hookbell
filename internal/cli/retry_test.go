package cli

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/robbydf/claude-hookbell/internal/config"
	"github.com/robbydf/claude-hookbell/internal/event"
	"github.com/robbydf/claude-hookbell/internal/state"
)

// retryRig points both channels at counting servers. slackFail and tgFail
// give the number of leading requests that fail with the given status
// (-1 = always); okBody is returned afterwards.
type retryRig struct {
	slackCalls, tgCalls atomic.Int32
	slackS, tgS         *httptest.Server
	mu                  sync.Mutex
	sleeps              []time.Duration
}

func newRetryRig(t *testing.T, slackStatus, slackFail, tgStatus, tgFail int) *retryRig {
	t.Helper()
	r := &retryRig{}
	r.slackS = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		n := int(r.slackCalls.Add(1))
		if slackFail < 0 || n <= slackFail {
			w.WriteHeader(slackStatus)
			return
		}
		_, _ = io.WriteString(w, `{"ok":true,"channel":"C1","ts":"1.2"}`)
	}))
	r.tgS = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		n := int(r.tgCalls.Add(1))
		if tgFail < 0 || n <= tgFail {
			w.WriteHeader(tgStatus)
			_, _ = io.WriteString(w, `{"ok":false,"description":"nope"}`)
			return
		}
		_, _ = io.WriteString(w, `{"ok":true,"result":{"message_id":7,"chat":{"id":42}}}`)
	}))
	t.Cleanup(r.slackS.Close)
	t.Cleanup(r.tgS.Close)
	t.Setenv("HOOKBELL_SLACK_API_URL", r.slackS.URL)
	t.Setenv("HOOKBELL_TELEGRAM_API_URL", r.tgS.URL)
	oldS, oldJ := retrySleep, retryJitter
	retrySleep = func(ctx context.Context, d time.Duration) error {
		r.mu.Lock()
		r.sleeps = append(r.sleeps, d)
		r.mu.Unlock()
		return nil
	}
	retryJitter = func() time.Duration { return 0 }
	t.Cleanup(func() { retrySleep, retryJitter = oldS, oldJ })
	return r
}

func logText(t *testing.T) string {
	t.Helper()
	cfg, _, err := config.LoadLenient()
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(cfg.General.LogFile)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestDeliveryRetries(t *testing.T) {
	cases := []struct {
		name                       string
		env                        string // HOOKBELL_RETRIES ("" = default 2)
		slackStatus, slackFail     int
		tgStatus, tgFail           int
		wantSlack, wantTG          int32
		wantMsgs                   int
		wantSleeps                 int
		wantGaveUp, wantRetryDebug bool
	}{
		{"5xx then success on both", "", 500, 1, 503, 1, 2, 2, 2, 2, false, true},
		{"gives up after 3 attempts", "", 500, -1, 502, -1, 3, 3, 0, 4, true, true},
		{"retries=0 disables", "0", 500, -1, 500, -1, 1, 1, 0, 0, true, false},
		{"retries=1", "1", 500, -1, 500, -1, 2, 2, 0, 2, true, true},
		{"400 and 403 not retried", "", 400, -1, 403, -1, 1, 1, 0, 0, true, false},
		{"429 then success", "", 429, 1, 429, 1, 2, 2, 2, 2, false, true},
		{"one channel fails hard, other ok", "", 500, -1, 400, 0, 3, 1, 1, 2, true, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setup(t, "")
			r := newRetryRig(t, tc.slackStatus, tc.slackFail, tc.tgStatus, tc.tgFail)
			if tc.env != "" {
				t.Setenv("HOOKBELL_RETRIES", tc.env)
			}
			if code, out := hook(t, "permission", permIn); code != 0 || out != "" {
				t.Fatalf("code=%d out=%q", code, out)
			}
			if r.slackCalls.Load() != tc.wantSlack || r.tgCalls.Load() != tc.wantTG {
				t.Errorf("slack=%d telegram=%d want %d/%d", r.slackCalls.Load(), r.tgCalls.Load(), tc.wantSlack, tc.wantTG)
			}
			if len(r.sleeps) != tc.wantSleeps {
				t.Errorf("sleeps=%v want %d", r.sleeps, tc.wantSleeps)
			}
			st, _ := state.OpenDefault().Read()
			if len(st.Messages) != tc.wantMsgs {
				t.Errorf("messages=%d want %d", len(st.Messages), tc.wantMsgs)
			}
			log := logText(t)
			if got := strings.Contains(log, "send failed\"") || strings.Contains(log, `"msg":"send failed"`); got != tc.wantGaveUp {
				t.Errorf("final failure logged=%v want %v\n%s", got, tc.wantGaveUp, log)
			}
			if got := strings.Contains(log, "retrying"); got != tc.wantRetryDebug {
				t.Errorf("retry debug logged=%v want %v\n%s", got, tc.wantRetryDebug, log)
			}
			for _, secret := range []string{"xoxb-test-token", "123456:ABC", r.tgS.URL, r.slackS.URL} {
				if strings.Contains(log, secret) {
					t.Errorf("log leaks %q", secret)
				}
			}
		})
	}
}

// A channel stuck in backoff must not delay the other one.
func TestRetryBackoffDoesNotBlockOtherChannel(t *testing.T) {
	setup(t, "")
	r := newRetryRig(t, 500, -1, 0, 0) // Slack always 500, Telegram healthy
	release := make(chan struct{})
	slackSleeping := make(chan struct{}, 1)
	retrySleep = func(ctx context.Context, d time.Duration) error {
		select {
		case slackSleeping <- struct{}{}:
		default:
		}
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	done := make(chan struct{})
	go func() {
		hook(t, "permission", permIn)
		close(done)
	}()
	select {
	case <-slackSleeping:
	case <-time.After(10 * time.Second):
		t.Fatal("slack never entered backoff")
	}
	// Slack is mid-backoff; Telegram must already have been delivered.
	if r.tgCalls.Load() != 1 {
		t.Errorf("telegram calls=%d while slack backs off", r.tgCalls.Load())
	}
	select {
	case <-done:
		t.Fatal("delivery returned before slack finished its retries")
	default:
	}
	close(release)
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("delivery did not finish")
	}
	if r.slackCalls.Load() != 3 || r.tgCalls.Load() != 1 {
		t.Errorf("slack=%d telegram=%d", r.slackCalls.Load(), r.tgCalls.Load())
	}
}

// sendAll (used by `hookbell test` and the respond hook) never retries.
func TestSendAllDoesNotRetry(t *testing.T) {
	setup(t, "")
	r := newRetryRig(t, 500, -1, 500, -1)
	cfg, _, err := config.LoadLenient()
	if err != nil {
		t.Fatal(err)
	}
	hc, err := newHTTPClient(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	res := sendAll(context.Background(), cfg, event.Alert{Kind: "test", Project: "p"}, []string{"slack", "telegram"}, hc)
	for _, x := range res {
		if x.Err == nil || x.Attempts != 1 {
			t.Errorf("%s: err=%v attempts=%d", x.Name, x.Err, x.Attempts)
		}
	}
	if r.slackCalls.Load() != 1 || r.tgCalls.Load() != 1 || len(r.sleeps) != 0 {
		t.Errorf("slack=%d telegram=%d sleeps=%v", r.slackCalls.Load(), r.tgCalls.Load(), r.sleeps)
	}
}
