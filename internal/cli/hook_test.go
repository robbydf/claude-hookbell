package cli

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/robbydf/claude-hookbell/internal/idle"
	"github.com/robbydf/claude-hookbell/internal/install"
	"github.com/robbydf/claude-hookbell/internal/secrets"
	"github.com/robbydf/claude-hookbell/internal/state"
)

// fakeBackend is an in-memory keychain.
type fakeBackend struct {
	mu   sync.Mutex
	m    map[string]string
	fail bool
}

func (f *fakeBackend) Get(_, k string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail {
		return "", io.ErrClosedPipe
	}
	if v, ok := f.m[k]; ok {
		return v, nil
	}
	return "", secrets.ErrNotFound
}

func (f *fakeBackend) Set(_, k, v string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail {
		return io.ErrClosedPipe
	}
	if f.m == nil {
		f.m = map[string]string{}
	}
	f.m[k] = v
	return nil
}

func (f *fakeBackend) Delete(_, k string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.m, k)
	return nil
}

// fakes records request bodies sent to fake Slack and Telegram servers.
type fakes struct {
	mu      sync.Mutex
	slack   []string
	tg      []string
	webhook string // URL returned by getWebhookInfo
	reqs    []string
	slackS  *httptest.Server
	tgS     *httptest.Server
}

func (f *fakes) bodies() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Join(f.reqs, "\n")
}

func newFakes(t *testing.T) *fakes {
	t.Helper()
	f := &fakes{}
	f.slackS = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		defer f.mu.Unlock()
		f.reqs = append(f.reqs, string(b))
		switch {
		case strings.HasSuffix(r.URL.Path, "/chat.postMessage"):
			f.slack = append(f.slack, string(b))
			_, _ = w.Write([]byte(`{"ok":true,"channel":"C1","ts":"1.2"}`))
		case strings.HasSuffix(r.URL.Path, "/auth.test"):
			_, _ = w.Write([]byte(`{"ok":true,"user_id":"UBOT","team":"Acme Team"}`))
		case strings.HasSuffix(r.URL.Path, "/conversations.open"):
			_, _ = w.Write([]byte(`{"ok":true,"channel":{"id":"D99"}}`))
		default:
			_, _ = w.Write([]byte(`{"ok":false,"error":"unknown"}`))
		}
	}))
	f.tgS = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		defer f.mu.Unlock()
		f.reqs = append(f.reqs, string(b))
		switch {
		case strings.HasSuffix(r.URL.Path, "/sendMessage"):
			f.tg = append(f.tg, string(b))
			_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":7,"chat":{"id":42}}}`))
		case strings.HasSuffix(r.URL.Path, "/getMe"):
			_, _ = w.Write([]byte(`{"ok":true,"result":{"username":"hb_bot"}}`))
		case strings.HasSuffix(r.URL.Path, "/getWebhookInfo"):
			_, _ = w.Write([]byte(`{"ok":true,"result":{"url":` + strconv.Quote(f.webhook) + `}}`))
		case strings.HasSuffix(r.URL.Path, "/getUpdates"):
			_, _ = w.Write([]byte(`{"ok":true,"result":[{"update_id":1,"message":{"text":"/start","chat":{"id":42,"type":"private"},"from":{"username":"alice","first_name":"Alice"}}}]}`))
		default:
			_, _ = w.Write([]byte(`{"ok":false,"description":"unknown"}`))
		}
	}))
	t.Cleanup(f.slackS.Close)
	t.Cleanup(f.tgS.Close)
	return f
}

// setup creates a temp environment with both channels enabled and returns the
// fakes. extra is appended to the [noise]/[general] TOML.
func setup(t *testing.T, extra string) *fakes {
	t.Helper()
	f := newFakes(t)
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.toml")
	cfg := `[general]
env_overrides = true
content_level = "full"
log_file = "` + filepath.ToSlash(filepath.Join(dir, "hb.log")) + `"
[noise]
only_when_away = false
min_task_duration = "30s"
` + extra + `
[channels.slack]
enabled = true
mode = "bot"
channel = "C1"
[channels.telegram]
enabled = true
chat_id = "42"
`
	if err := os.WriteFile(cfgPath, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOOKBELL_CONFIG", cfgPath)
	t.Setenv("HOOKBELL_STATE_DIR", filepath.Join(dir, "state"))
	t.Setenv("HOOKBELL_NO_DETACH", "1")
	t.Setenv("HOOKBELL_DEBUG", "1")
	t.Setenv("HOOKBELL_LOG_FILE", "")
	t.Setenv("HOOKBELL_CA_BUNDLE", "")
	t.Setenv("NODE_EXTRA_CA_CERTS", "")
	t.Setenv("HOOKBELL_SLACK_API_URL", f.slackS.URL)
	t.Setenv("HOOKBELL_TELEGRAM_API_URL", f.tgS.URL)
	t.Setenv("HOOKBELL_SLACK_BOT_TOKEN", "xoxb-test-token-123456")
	t.Setenv("HOOKBELL_TELEGRAM_BOT_TOKEN", "123456:ABCdefGhIJKlmNoPQRsTUVwxyz")
	t.Setenv("HOOKBELL_SLACK_WEBHOOK_URL", "")
	oldIdle, oldStore := idleDetector, secretStore
	idleDetector = func() idle.Detector { return idle.Fixed(time.Hour, nil) }
	secretStore = func() *secrets.Store { return secrets.NewWith(&fakeBackend{}, os.Getenv) }
	t.Cleanup(func() { idleDetector, secretStore = oldIdle, oldStore })
	return f
}

func hook(t *testing.T, kind, stdin string) (code int, stdout string) {
	t.Helper()
	var out, errb bytes.Buffer
	code = Run([]string{"hook", kind}, strings.NewReader(stdin), &out, &errb)
	if errb.Len() != 0 {
		t.Errorf("stderr not empty: %q", errb.String())
	}
	return code, out.String()
}

const permIn = `{"session_id":"sess-SECRETID-1","transcript_path":"","cwd":"/tmp/proj","hook_event_name":"Notification","message":"Claude needs your permission to use Bash","notification_type":"permission_prompt"}`

func TestPermissionDeliveredToBoth(t *testing.T) {
	f := setup(t, "")
	code, out := hook(t, "permission", permIn)
	if code != 0 || out != "" {
		t.Fatalf("code=%d stdout=%q", code, out)
	}
	if len(f.slack) != 1 || len(f.tg) != 1 {
		t.Fatalf("slack=%d telegram=%d", len(f.slack), len(f.tg))
	}
	if !strings.Contains(f.slack[0], "permission to use Bash") {
		t.Errorf("slack body: %s", f.slack[0])
	}
	if strings.Contains(f.bodies(), "SECRETID") {
		t.Error("session_id leaked into a request body")
	}
	st, _ := state.OpenDefault().Read()
	if len(st.Messages) != 2 || st.Messages[0].SessionID != "sess-SECRETID-1" {
		t.Errorf("messages: %+v", st.Messages)
	}
}

func TestStdoutEmptyForEveryKind(t *testing.T) {
	setup(t, "")
	ins := map[string]string{
		"permission":    permIn,
		"idle":          `{"session_id":"s","hook_event_name":"Notification","message":"m","notification_type":"idle_prompt"}`,
		"question":      `{"session_id":"s","hook_event_name":"PreToolUse","tool_name":"AskUserQuestion","tool_input":{"questions":[{"question":"A?"}]}}`,
		"plan":          `{"session_id":"s","hook_event_name":"PreToolUse","tool_name":"ExitPlanMode","tool_input":{"plan":"p"}}`,
		"finished":      `{"session_id":"s","hook_event_name":"Stop","last_assistant_message":"done"}`,
		"turn-start":    `{"session_id":"s","hook_event_name":"UserPromptSubmit","prompt":"hi","session_title":"T"}`,
		"session-start": `{"session_id":"s","hook_event_name":"SessionStart","session_title":"T"}`,
		"bogus":         `{}`,
	}
	for k, in := range ins {
		if code, out := hook(t, k, in); code != 0 || out != "" {
			t.Errorf("%s: code=%d stdout=%q", k, code, out)
		}
	}
}

func TestRobustness(t *testing.T) {
	setup(t, "")
	if code, out := hook(t, "permission", "not json"); code != 0 || out != "" {
		t.Errorf("malformed: %d %q", code, out)
	}
	if code, out := hook(t, "permission", ""); code != 0 || out != "" {
		t.Errorf("empty: %d %q", code, out)
	}
	// Broken config.
	t.Setenv("HOOKBELL_CONFIG", filepath.Join(t.TempDir(), "x.toml"))
	_ = os.WriteFile(os.Getenv("HOOKBELL_CONFIG"), []byte("this is [not toml"), 0o600)
	if code, out := hook(t, "permission", permIn); code != 0 || out != "" {
		t.Errorf("bad config: %d %q", code, out)
	}
	// Missing config file: defaults, no channels.
	t.Setenv("HOOKBELL_CONFIG", filepath.Join(t.TempDir(), "missing.toml"))
	if code, out := hook(t, "permission", permIn); code != 0 || out != "" {
		t.Errorf("missing config: %d %q", code, out)
	}
}

func TestBadSecretsStillExitZero(t *testing.T) {
	f := setup(t, "")
	t.Setenv("HOOKBELL_SLACK_BOT_TOKEN", "")
	t.Setenv("HOOKBELL_TELEGRAM_BOT_TOKEN", "")
	code, out := hook(t, "permission", permIn)
	if code != 0 || out != "" {
		t.Fatalf("%d %q", code, out)
	}
	if len(f.slack)+len(f.tg) != 0 {
		t.Error("sent without secrets")
	}
	log, _ := os.ReadFile(filepath.Join(filepath.Dir(os.Getenv("HOOKBELL_CONFIG")), "hb.log"))
	if !strings.Contains(string(log), "secret not found") {
		t.Errorf("log: %s", log)
	}
}

func TestTurnStartThenShortFinished(t *testing.T) {
	f := setup(t, "")
	hook(t, "turn-start", `{"session_id":"s1","hook_event_name":"UserPromptSubmit","prompt":"x"}`)
	hook(t, "finished", `{"session_id":"s1","hook_event_name":"Stop","last_assistant_message":"done"}`)
	if len(f.slack)+len(f.tg) != 0 {
		t.Fatal("short finished turn should not alert")
	}
	// A different session with no recorded start still alerts.
	hook(t, "finished", `{"session_id":"s2","hook_event_name":"Stop","last_assistant_message":"done"}`)
	if len(f.slack) != 1 {
		t.Fatalf("slack=%d", len(f.slack))
	}
}

func TestFinishedHeldWhileBackgroundPending(t *testing.T) {
	f := setup(t, "")
	stop := func(tasks string) string {
		return `{"session_id":"sb","hook_event_name":"Stop","last_assistant_message":"done","background_tasks":` + tasks + `}`
	}
	hook(t, "turn-start", `{"session_id":"sb","hook_event_name":"UserPromptSubmit","prompt":"x"}`)
	startedAt := func() time.Time {
		st, _ := state.OpenDefault().Read()
		return st.TurnStarts["sb"]
	}
	before := startedAt()

	hook(t, "finished", stop(`[{"id":"a1","type":"subagent","status":"running","description":"step 2"}]`))
	if len(f.slack)+len(f.tg) != 0 {
		t.Fatal("finished sent while a subagent is running")
	}
	log, _ := os.ReadFile(filepath.Join(filepath.Dir(os.Getenv("HOOKBELL_CONFIG")), "hb.log"))
	if !strings.Contains(string(log), "background-pending") {
		t.Errorf("log: %s", log)
	}
	st, _ := state.OpenDefault().Read()
	if len(st.Dedupe) != 0 || len(st.Sends) != 0 || !startedAt().Equal(before) {
		t.Errorf("held stop touched state: %+v", st)
	}

	// A monitor alone does not hold; use a session without a recorded start so
	// the short-turn filter does not apply.
	hook(t, "finished", `{"session_id":"sm","hook_event_name":"Stop","last_assistant_message":"done","background_tasks":[{"id":"m","type":"monitor","status":"running"}]}`)
	if len(f.slack) != 1 {
		t.Fatalf("monitor-only: slack=%d", len(f.slack))
	}
	// Empty list sends too (different session, so not deduped).
	hook(t, "finished", `{"session_id":"se","hook_event_name":"Stop","last_assistant_message":"done","background_tasks":[]}`)
	if len(f.slack) != 2 {
		t.Fatalf("empty list: slack=%d", len(f.slack))
	}
}

func TestFinishedNotHeldWhenSettingOff(t *testing.T) {
	f := setup(t, "hold_finished_while_background = false")
	hook(t, "finished", `{"session_id":"s9","hook_event_name":"Stop","last_assistant_message":"done","background_tasks":[{"type":"subagent","status":"running"}]}`)
	if len(f.slack) != 1 {
		t.Fatalf("slack=%d", len(f.slack))
	}
}

func TestDedupeAndDisabled(t *testing.T) {
	f := setup(t, "")
	hook(t, "permission", permIn)
	hook(t, "permission", permIn)
	if len(f.slack) != 1 {
		t.Errorf("dedupe: slack=%d", len(f.slack))
	}
	t.Setenv("HOOKBELL_EVENTS_IDLE", "false")
	hook(t, "idle", `{"session_id":"z","hook_event_name":"Notification","message":"m","notification_type":"idle_prompt"}`)
	if len(f.slack) != 1 {
		t.Errorf("disabled event sent: %d", len(f.slack))
	}
}

func TestAwaySuppresses(t *testing.T) {
	f := setup(t, "")
	t.Setenv("HOOKBELL_ONLY_WHEN_AWAY", "true")
	idleDetector = func() idle.Detector { return idle.Fixed(time.Second, nil) }
	hook(t, "permission", permIn)
	if len(f.slack) != 0 {
		t.Fatal("user active should suppress")
	}
}

func TestMinimalLevelBody(t *testing.T) {
	f := setup(t, "")
	t.Setenv("HOOKBELL_CONTENT_LEVEL", "minimal")
	in := `{"session_id":"s","cwd":"/tmp/proj","hook_event_name":"PreToolUse","tool_name":"ExitPlanMode","tool_input":{"plan":"TOPSECRETPLAN"}}`
	hook(t, "plan", in)
	b := f.bodies()
	if len(f.slack) != 1 || len(f.tg) != 1 {
		t.Fatalf("not delivered: %s", b)
	}
	for _, bad := range []string{"TOPSECRETPLAN", "ExitPlanMode"} {
		if strings.Contains(b, bad) {
			t.Errorf("minimal body contains %q", bad)
		}
	}
}

func TestSessionTitleCachedFromTurnStart(t *testing.T) {
	f := setup(t, "")
	hook(t, "turn-start", `{"session_id":"s9","hook_event_name":"UserPromptSubmit","prompt":"x","session_title":"Refactor widgets"}`)
	hook(t, "permission", `{"session_id":"s9","cwd":"/tmp/proj","hook_event_name":"Notification","message":"m","notification_type":"permission_prompt"}`)
	if len(f.slack) != 1 || !strings.Contains(f.slack[0], "Refactor widgets") {
		t.Fatalf("slack: %v", f.slack)
	}
	if strings.Contains(f.bodies(), "s9\"") && strings.Contains(f.bodies(), "session_id") {
		t.Error("session id leaked")
	}
}

func TestBadCABundleAbortsDelivery(t *testing.T) {
	f := setup(t, "")
	t.Setenv("HOOKBELL_CA_BUNDLE", filepath.Join(t.TempDir(), "nope.pem"))
	hook(t, "permission", permIn)
	if len(f.slack)+len(f.tg) != 0 {
		t.Fatal("delivered despite bad CA bundle")
	}
}

func TestBadInheritedCABundleStillDelivers(t *testing.T) {
	f := setup(t, "")
	logPath := filepath.Join(t.TempDir(), "hb.log")
	t.Setenv("HOOKBELL_LOG_FILE", logPath)
	t.Setenv("NODE_EXTRA_CA_CERTS", filepath.Join(t.TempDir(), "nope.pem"))
	hook(t, "permission", permIn)
	if len(f.slack) != 1 || len(f.tg) != 1 {
		t.Fatalf("not delivered with bad NODE_EXTRA_CA_CERTS: %d %d", len(f.slack), len(f.tg))
	}
	log, _ := os.ReadFile(logPath)
	if !strings.Contains(string(log), "system trust store") {
		t.Errorf("no warning logged: %s", log)
	}
}

func TestBadExplicitCABundleDoesNotConsumeSlots(t *testing.T) {
	f := setup(t, "")
	bad := filepath.Join(t.TempDir(), "nope.pem")
	t.Setenv("HOOKBELL_CA_BUNDLE", bad)
	hook(t, "permission", permIn)
	if len(f.slack)+len(f.tg) != 0 {
		t.Fatal("delivered despite bad CA bundle")
	}
	t.Setenv("HOOKBELL_CA_BUNDLE", "")
	hook(t, "permission", permIn) // would be deduped had the first attempt recorded a slot
	if len(f.slack) != 1 {
		t.Fatalf("retry suppressed, slots were consumed: %d", len(f.slack))
	}
}

func TestDoctorBrokenCABundleLevels(t *testing.T) {
	setup(t, "")
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	t.Setenv("NODE_EXTRA_CA_CERTS", filepath.Join(t.TempDir(), "nope.pem"))
	var out bytes.Buffer
	Run([]string{"doctor"}, nil, &out, &out)
	if !strings.Contains(out.String(), "! CA bundle") || strings.Contains(out.String(), "✗ CA bundle") {
		t.Errorf("inherited should warn:\n%s", out.String())
	}
	t.Setenv("HOOKBELL_CA_BUNDLE", filepath.Join(t.TempDir(), "nope2.pem"))
	out.Reset()
	if code := Run([]string{"doctor"}, nil, &out, &out); code == 0 || !strings.Contains(out.String(), "✗ CA bundle") {
		t.Errorf("explicit should fail (%d):\n%s", code, out.String())
	}
}

func TestIdleUnknownFailsOpenWithDebugLog(t *testing.T) {
	f := setup(t, "")
	logPath := filepath.Join(t.TempDir(), "hb.log")
	t.Setenv("HOOKBELL_LOG_FILE", logPath)
	t.Setenv("HOOKBELL_ONLY_WHEN_AWAY", "true")
	idleDetector = func() idle.Detector { return idle.Fixed(0, errors.New("probe-boom")) }
	hook(t, "permission", permIn)
	if len(f.slack) != 1 {
		t.Fatal("should fail open")
	}
	log, _ := os.ReadFile(logPath)
	for _, want := range []string{"idle unknown", `"method":"fixed"`, "probe-boom"} {
		if !strings.Contains(string(log), want) {
			t.Errorf("log missing %q: %s", want, log)
		}
	}
}

func TestContentLevelCaseInsensitive(t *testing.T) {
	f := setup(t, "")
	t.Setenv("HOOKBELL_CONTENT_LEVEL", " Full ")
	hook(t, "permission", permIn)
	if len(f.slack) != 1 {
		t.Fatal("mis-cased level dropped the alert")
	}
}

func TestInvalidChannelLevelFallsBackToMinimal(t *testing.T) {
	f := setup(t, "")
	logPath := filepath.Join(t.TempDir(), "hb.log")
	t.Setenv("HOOKBELL_LOG_FILE", logPath)
	t.Setenv("HOOKBELL_CONTENT_LEVEL", "full")
	t.Setenv("HOOKBELL_SLACK_CONTENT_LEVEL", "verbose")
	hook(t, "permission", permIn)
	if len(f.slack) != 1 || len(f.tg) != 1 {
		t.Fatalf("alert dropped: %d %d", len(f.slack), len(f.tg))
	}
	if strings.Contains(f.slack[0], "echo") || strings.Contains(f.slack[0], "Bash") {
		t.Errorf("slack not minimal: %s", f.slack[0])
	}
	log, _ := os.ReadFile(logPath)
	if !strings.Contains(string(log), "verbose") {
		t.Errorf("no error logged: %s", log)
	}
	var out bytes.Buffer
	if code := Run([]string{"doctor"}, nil, &out, &out); code == 0 || !strings.Contains(out.String(), "✗ config") {
		t.Errorf("doctor should flag invalid level (%d): %s", code, out.String())
	}
}

func TestGitTimeoutGenerous(t *testing.T) {
	if gitTimeout < time.Second {
		t.Fatalf("gitTimeout = %s, want >= 1s", gitTimeout)
	}
}

func TestTestCommand(t *testing.T) {
	f := setup(t, "")
	var out bytes.Buffer
	if code := Run([]string{"test"}, nil, &out, &out); code != 0 {
		t.Fatalf("%d %s", code, out.String())
	}
	if len(f.slack) != 1 || len(f.tg) != 1 || !strings.Contains(out.String(), "✓ slack") {
		t.Fatalf("%s", out.String())
	}
	if !strings.Contains(f.slack[0], "test alert") {
		t.Errorf("body: %s", f.slack[0])
	}
	out.Reset()
	t.Setenv("HOOKBELL_TELEGRAM_BOT_TOKEN", "")
	if code := Run([]string{"test", "--channel", "telegram"}, nil, &out, &out); code != 1 || !strings.Contains(out.String(), "✗ telegram") {
		t.Fatalf("%d %s", code, out.String())
	}
}

func TestDoctor(t *testing.T) {
	setup(t, "")
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	var out bytes.Buffer
	code := Run([]string{"doctor"}, nil, &out, &out)
	s := out.String()
	if code != 0 {
		t.Fatalf("code %d\n%s", code, s)
	}
	for _, want := range []string{"slack connected (workspace Acme Team)", "telegram connected (@hb_bot)", "CA bundle: none", "idle detection"} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q in\n%s", want, s)
		}
	}
	if strings.Contains(s, "xoxb-test-token-123456") {
		t.Error("doctor printed a raw secret")
	}
}

func TestInstallUninstallRoundTrip(t *testing.T) {
	p := filepath.Join(t.TempDir(), "settings.json")
	orig := []byte("{\n  \"model\": \"x\",\n  \"hooks\": {\n    \"Stop\": [\n      {\n        \"hooks\": [\n          {\n            \"type\": \"command\",\n            \"command\": \"echo hi\"\n          }\n        ]\n      }\n    ]\n  }\n}\n")
	if err := os.WriteFile(p, orig, 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	fake := filepath.Join(t.TempDir(), "hookbell")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if code := Run([]string{"install", "--settings", p, "--binary", fake}, nil, &out, &out); code != 0 {
		t.Fatalf("%s", out.String())
	}
	data, _ := os.ReadFile(p)
	if st := install.Inspect(data); len(st.Missing) != 0 {
		t.Errorf("missing: %v", st.Missing)
	}
	if code := Run([]string{"uninstall", "--settings", p}, nil, &out, &out); code != 0 {
		t.Fatalf("%s", out.String())
	}
	got, _ := os.ReadFile(p)
	if !bytes.Equal(got, orig) {
		t.Errorf("not restored:\n%s", got)
	}
}

func TestVersionAndHelp(t *testing.T) {
	var out, errb bytes.Buffer
	if Run([]string{"version"}, nil, &out, &errb) != 0 || !strings.HasPrefix(out.String(), "hookbell ") {
		t.Error(out.String())
	}
	out.Reset()
	if Run([]string{"help"}, nil, &out, &errb) != 0 || !strings.Contains(out.String(), "Usage") {
		t.Error("help")
	}
	if Run([]string{"nope"}, nil, &out, &errb) != 2 {
		t.Error("unknown command should exit 2")
	}
}

func TestBuiltBinaryHotPathFast(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the binary")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "hookbell")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	build := exec.Command("go", "build", "-o", bin, "github.com/robbydf/claude-hookbell/cmd/hookbell")
	build.Env = append(os.Environ(), "GOTOOLCHAIN=local", "CGO_ENABLED=0")
	if b, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, b)
	}
	cfg := filepath.Join(dir, "config.toml")
	_ = os.WriteFile(cfg, []byte("[general]\nenv_overrides = true\n[noise]\nonly_when_away = false\nrate_limit = \"1000/1m\"\n[channels.slack]\nenabled = true\nmode = \"bot\"\nchannel = \"C1\"\n"), 0o600)
	// Windows Defender scans a freshly built unsigned exe on first launch,
	// inflating the first run on CI, so assert on the fastest of three runs.
	best := time.Duration(1<<63 - 1)
	for i := 0; i < 3; i++ {
		cmd := exec.Command(bin, "hook", "permission")
		cmd.Env = append(os.Environ(),
			"HOOKBELL_CONFIG="+cfg, "HOOKBELL_STATE_DIR="+filepath.Join(dir, "state"),
			"HOOKBELL_LOG_FILE="+filepath.Join(dir, "hb.log"), "HOOKBELL_NO_DETACH=",
			"HOOKBELL_SLACK_API_URL=http://127.0.0.1:1", "HOOKBELL_SLACK_BOT_TOKEN=xoxb-test-token-123456")
		cmd.Stdin = strings.NewReader(strings.Replace(permIn, "sess-SECRETID-1", fmt.Sprintf("sess-fast-%d", i), 1))
		var out, errb bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &errb
		start := time.Now()
		err := cmd.Run()
		el := time.Since(start)
		if err != nil || out.Len() != 0 || errb.Len() != 0 {
			t.Fatalf("run %d: err=%v stdout=%q stderr=%q", i, err, out.String(), errb.String())
		}
		t.Logf("run %d took %s", i, el)
		best = min(best, el)
	}
	if best >= 300*time.Millisecond {
		t.Errorf("fastest hook run took %s", best)
	}
	// Every run must have spawned a child: one "send failed" line per run.
	deadline := time.Now().Add(10 * time.Second)
	n := 0
	for time.Now().Before(deadline) {
		b, _ := os.ReadFile(filepath.Join(dir, "hb.log"))
		if n = strings.Count(string(b), "send failed"); n >= 3 {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Errorf("detached children logged %d delivery failures, want 3", n)
}

func TestBuiltBinaryRelativeStateDirDelivers(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the binary")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "hookbell")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	build := exec.Command("go", "build", "-o", bin, "github.com/robbydf/claude-hookbell/cmd/hookbell")
	build.Env = append(os.Environ(), "GOTOOLCHAIN=local", "CGO_ENABLED=0")
	if b, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, b)
	}
	work := filepath.Join(dir, "work")
	if err := os.Mkdir(work, 0o700); err != nil {
		t.Fatal(err)
	}
	cwd := filepath.Join(work, "cwd") // state is "../state": inside cwd it would be ignored
	if err := os.Mkdir(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, "config.toml"), []byte("[general]\nenv_overrides = true\n[noise]\nonly_when_away = false\nrate_limit = \"1000/1m\"\n[channels.slack]\nenabled = true\nmode = \"bot\"\nchannel = \"C1\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// The detached child may still be writing state when the test ends;
	// retry removal so TempDir cleanup does not race it.
	t.Cleanup(func() {
		stable := 0
		for i := 0; i < 100 && stable < 5; i++ {
			if os.RemoveAll(filepath.Join(work, "state")) == nil {
				if _, err := os.Stat(filepath.Join(work, "state")); err != nil {
					stable++
				} else {
					stable = 0
				}
			} else {
				stable = 0
			}
			time.Sleep(100 * time.Millisecond)
		}
	})
	got := make(chan struct{}, 8)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "chat.postMessage") {
			select {
			case got <- struct{}{}:
			default:
			}
		}
		_, _ = w.Write([]byte(`{"ok":true,"ts":"1.1","channel":"C1","user_id":"U1"}`))
	}))
	defer srv.Close()
	cmd := exec.Command(bin, "hook", "permission")
	cmd.Dir = cwd
	cmd.Env = append(os.Environ(),
		"HOOKBELL_CONFIG=../config.toml", "HOOKBELL_STATE_DIR=../state",
		"HOOKBELL_LOG_FILE="+filepath.Join(dir, "hb.log"), "HOOKBELL_NO_DETACH=",
		"HOOKBELL_SLACK_API_URL="+srv.URL, "HOOKBELL_SLACK_BOT_TOKEN=xoxb-test-token-123456")
	cmd.Stdin = strings.NewReader(permIn)
	if out, err := cmd.CombinedOutput(); err != nil || len(out) != 0 {
		t.Fatalf("run: err=%v out=%q", err, out)
	}
	select {
	case <-got:
	case <-time.After(5 * time.Second):
		log, _ := os.ReadFile(filepath.Join(dir, "hb.log"))
		t.Fatalf("no Slack request within 5s; log:\n%s", log)
	}
}

func TestInstallBinaryAbsoluteAndMustExist(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "hookbell"), []byte("x"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	p := filepath.Join(t.TempDir(), "settings.json")
	var out bytes.Buffer
	if code := Run([]string{"install", "--settings", p, "--binary", "./hookbell"}, nil, &out, &out); code != 0 {
		t.Fatalf("%s", out.String())
	}
	data, _ := os.ReadFile(p)
	want, _ := filepath.Abs("hookbell")
	assertExecHandlers(t, data, want)
	for c := range settingsHandlerCommands(t, data) {
		if strings.HasPrefix(c, "./hookbell") {
			t.Errorf("relative path left in settings: %q", c)
		}
	}

	// Nonexistent and directory paths fail and write nothing.
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "adir"), 0o700); err != nil {
		t.Fatal(err)
	}
	missingAbs := filepath.Join(t.TempDir(), "nope", "hookbell")
	for _, b := range []string{"./nope/hookbell", missingAbs, "sub"} {
		p2 := filepath.Join(t.TempDir(), "settings.json")
		out.Reset()
		if code := Run([]string{"install", "--settings", p2, "--binary", b}, nil, &out, &out); code == 0 {
			t.Errorf("%s: want failure, got\n%s", b, out.String())
		}
		if _, err := os.Stat(p2); err == nil {
			t.Errorf("%s: settings file was written", b)
		}
	}
	// A directory named hookbell is rejected too.
	if err := os.Mkdir(filepath.Join(dir, "sub", "hookbell"), 0o700); err != nil {
		t.Fatal(err)
	}
	p3 := filepath.Join(t.TempDir(), "settings.json")
	if code := Run([]string{"install", "--settings", p3, "--binary", "sub/hookbell"}, nil, &out, &out); code == 0 {
		t.Error("directory accepted as binary")
	}
}

// settingsHandlerCommands decodes a settings.json document and returns the set
// of hook handler command strings under "hooks", independent of JSON escaping.
func settingsHandlerCommands(t *testing.T, data []byte) map[string]bool {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatalf("settings not valid JSON: %v\n%s", err, data)
	}
	hooks, _ := doc["hooks"].(map[string]any)
	cmds := map[string]bool{}
	for _, groups := range hooks {
		gs, _ := groups.([]any)
		for _, g := range gs {
			group, _ := g.(map[string]any)
			handlers, _ := group["hooks"].([]any)
			for _, h := range handlers {
				handler, _ := h.(map[string]any)
				if c, ok := handler["command"].(string); ok {
					cmds[c] = true
				}
			}
		}
	}
	return cmds
}

func TestDoctorFlagsMissingInstalledBinary(t *testing.T) {
	setup(t, "")
	cfgDir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", cfgDir)
	missing := filepath.Join(t.TempDir(), "nope", "hookbell")
	var out bytes.Buffer
	if code := Run([]string{"install", "--settings", filepath.Join(cfgDir, "settings.json"), "--binary", missing}, nil, &out, &out); code == 0 {
		t.Fatal("install of a missing binary should fail")
	}
	// Write hooks pointing at a missing binary directly.
	doc, _, err := install.Merge([]byte("{}"), missing)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "settings.json"), doc, 0o600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	code := Run([]string{"doctor"}, nil, &out, &out)
	if code == 0 || !strings.Contains(out.String(), "✗ installed hook binary "+missing+" does not exist") {
		t.Fatalf("code %d\n%s", code, out.String())
	}
}

func specMatches(kind string, async bool, timeout int) bool {
	wa, wt := install.Spec(kind)
	return async == wa && timeout == wt
}

// assertExecHandlers checks that settings.json holds exactly one exec-form
// handler per canonical entry: command == bin, args == ["hook", kind], no shell
// quoting anywhere.
func assertExecHandlers(t *testing.T, data []byte, bin string) {
	t.Helper()
	var doc struct {
		Hooks map[string][]struct {
			Matcher string `json:"matcher"`
			Hooks   []struct {
				Type    string   `json:"type"`
				Command string   `json:"command"`
				Args    []string `json:"args"`
				Async   bool     `json:"async"`
				Timeout int      `json:"timeout"`
			} `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatalf("settings not valid JSON: %v\n%s", err, data)
	}
	got := map[install.Entry]bool{}
	for ev, groups := range doc.Hooks {
		for _, g := range groups {
			for _, h := range g.Hooks {
				if h.Type != "command" || h.Command != bin || len(h.Args) != 2 || h.Args[0] != "hook" || !specMatches(h.Args[1], h.Async, h.Timeout) {
					t.Errorf("bad exec handler %+v (want command %q)", h, bin)
					continue
				}
				got[install.Entry{Event: ev, Matcher: g.Matcher, Kind: h.Args[1]}] = true
			}
		}
	}
	want := install.Entries(bin)
	if len(got) != len(want) {
		t.Errorf("got %d exec handlers, want %d:\n%s", len(got), len(want), data)
	}
	for _, e := range want {
		if !got[e] {
			t.Errorf("missing exec handler %+v", e)
		}
	}
}

func doctorWithBinary(t *testing.T, bin string) (int, string) {
	t.Helper()
	setup(t, "")
	cfgDir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", cfgDir)
	doc, _, err := install.Merge([]byte("{}"), bin)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "settings.json"), doc, 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	code := Run([]string{"doctor"}, nil, &out, &out)
	return code, out.String()
}

func TestDoctorExpandsHomeAndEnv(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, "bin"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "bin", "hookbell"), []byte("x"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, b := range []string{"~/bin/hookbell", "$HOME/bin/hookbell", "${HOME}/bin/hookbell", "~/nope/hookbell"} {
		setup(t, "")
		t.Setenv("HOME", home)
		t.Setenv("USERPROFILE", home)
		cfgDir := t.TempDir()
		t.Setenv("CLAUDE_CONFIG_DIR", cfgDir)
		doc, _, _ := install.Merge([]byte("{}"), b)
		_ = os.WriteFile(filepath.Join(cfgDir, "settings.json"), doc, 0o600)
		var out bytes.Buffer
		code := Run([]string{"doctor"}, nil, &out, &out)
		s := out.String()
		if b == "~/nope/hookbell" {
			if code == 0 || !strings.Contains(s, "✗ installed hook binary ~/nope/hookbell does not exist") {
				t.Errorf("%s: want failure, code %d\n%s", b, code, s)
			}
		} else if strings.Contains(s, "installed hook binary") {
			t.Errorf("%s: unexpected binary complaint:\n%s", b, s)
		}
	}
}

func TestDoctorUnverifiableBinaryWarns(t *testing.T) {
	for _, b := range []string{"./bin/hookbell", "bin/hookbell", "$HOOKBELL_UNSET_VAR/hookbell"} {
		_, out := doctorWithBinary(t, b)
		if !strings.Contains(out, "! installed hook binary "+b+": cannot verify") {
			t.Errorf("%s: want warning:\n%s", b, out)
		}
		if strings.Contains(out, "✗ installed hook binary") {
			t.Errorf("%s: unexpected failure:\n%s", b, out)
		}
	}
	// A warning alone must not change the exit code.
	setup(t, "")
	cfgDir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", cfgDir)
	doc, _, _ := install.Merge([]byte("{}"), "./bin/hookbell")
	_ = os.WriteFile(filepath.Join(cfgDir, "settings.json"), doc, 0o600)
	var base, with bytes.Buffer
	_ = os.WriteFile(filepath.Join(cfgDir, "settings.json"), []byte("{}"), 0o600)
	c1 := Run([]string{"doctor"}, nil, &base, &base)
	_ = os.WriteFile(filepath.Join(cfgDir, "settings.json"), doc, 0o600)
	c2 := Run([]string{"doctor"}, nil, &with, &with)
	if c1 != c2 {
		t.Errorf("exit code changed by relative binary: %d vs %d", c1, c2)
	}
}

func TestInstallBareBinaryResolvesOnPath(t *testing.T) {
	dir := t.TempDir()
	name := "hookbell"
	if runtime.GOOS == "windows" {
		name = "hookbell.exe"
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	p := filepath.Join(t.TempDir(), "settings.json")
	var out bytes.Buffer
	if code := Run([]string{"install", "--settings", p, "--binary", name}, nil, &out, &out); code != 0 {
		t.Fatalf("%s", out.String())
	}
	data, _ := os.ReadFile(p)
	assertExecHandlers(t, data, filepath.Join(dir, name))

	t.Setenv("PATH", t.TempDir())
	p2 := filepath.Join(t.TempDir(), "settings.json")
	out.Reset()
	if code := Run([]string{"install", "--settings", p2, "--binary", name}, nil, &out, &out); code == 0 || !strings.Contains(out.String(), "not found on PATH; pass an absolute path") {
		t.Errorf("code %d\n%s", code, out.String())
	}
	if _, err := os.Stat(p2); err == nil {
		t.Error("settings file written")
	}
}

func TestInstallExecFormWithSpacesAndSwitching(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "My Tools")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	name := "hookbell"
	if runtime.GOOS == "windows" {
		name = "hookbell.exe"
	}
	bin := filepath.Join(dir, name)
	if err := os.WriteFile(bin, []byte("x"), 0o700); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "settings.json")
	var out bytes.Buffer
	run := func(args ...string) int {
		out.Reset()
		return Run(append([]string{"install", "--settings", p}, args...), nil, &out, &out)
	}
	if code := run("--binary", bin); code != 0 {
		t.Fatalf("%s", out.String())
	}
	data, _ := os.ReadFile(p)
	assertExecHandlers(t, data, bin)
	// Idempotent.
	if code := run("--binary", bin); code != 0 || !strings.Contains(out.String(), "nothing to do") {
		t.Fatalf("not idempotent: %s", out.String())
	}
	// Exec -> default shell form replaces, leaving no args behind.
	if code := run(); code != 0 {
		t.Fatalf("%s", out.String())
	}
	data, _ = os.ReadFile(p)
	cmds := settingsHandlerCommands(t, data)
	for c := range cmds {
		if !strings.HasPrefix(c, "hookbell hook ") {
			t.Errorf("unexpected command %q", c)
		}
	}
	if len(cmds) == 0 || strings.Contains(string(data), `"args"`) {
		t.Errorf("exec->shell: %v\n%s", cmds, data)
	}
	// Shell -> exec replaces without duplicating.
	if code := run("--binary", bin); code != 0 {
		t.Fatalf("%s", out.String())
	}
	data, _ = os.ReadFile(p)
	assertExecHandlers(t, data, bin)
	// Doctor reads the binary path from the exec form.
	setup(t, "")
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Dir(p))
	if err := os.Remove(bin); err != nil {
		t.Fatal(err)
	}
	var d bytes.Buffer
	if code := Run([]string{"doctor"}, nil, &d, &d); code == 0 || !strings.Contains(d.String(), "installed hook binary "+bin+" does not exist") {
		t.Errorf("doctor: %d\n%s", code, d.String())
	}
	// Uninstall removes the exec form.
	out.Reset()
	if code := Run([]string{"uninstall", "--settings", p}, nil, &out, &out); code != 0 {
		t.Fatal(out.String())
	}
	data, _ = os.ReadFile(p)
	if strings.Contains(string(data), "hookbell") {
		t.Errorf("not removed:\n%s", data)
	}
}

func TestResolveBinaryWindowsExeSuffix(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "hookbell.exe")
	if err := os.WriteFile(exe, []byte("x"), 0o700); err != nil {
		t.Fatal(err)
	}
	noExt := filepath.Join(dir, "hookbell")
	if got, err := resolveBinary(noExt, "windows"); err != nil || got != exe {
		t.Errorf("windows: %q %v", got, err)
	}
	if _, err := resolveBinary(noExt, "linux"); err == nil {
		t.Error("linux must not try .exe")
	}
	if got, err := resolveBinary(exe, "windows"); err != nil || got != exe {
		t.Errorf("explicit .exe: %q %v", got, err)
	}
	if _, err := resolveBinary(filepath.Join(dir, "sub", "hookbell"), "windows"); err == nil {
		t.Error("missing file accepted")
	}
}

func TestDeliverCmdUsesSpoolDir(t *testing.T) {
	dir := t.TempDir()
	cmd := deliverCmd("hookbell", "x.json", dir)
	if cmd.Dir != dir {
		t.Fatalf("Dir = %q, want %q", cmd.Dir, dir)
	}
}

func TestDeliverCmdAbsolutisesRelativePathEnv(t *testing.T) {
	cwd := filepath.Join(t.TempDir(), "cwd")
	if err := os.Mkdir(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(cwd)
	rel := func(k string) string {
		if k == "HOOKBELL_STATE_DIR" {
			return filepath.Join("..", "rel-"+k) // inside the project it would be ignored
		}
		return "rel-" + k
	}
	for _, k := range []string{"HOOKBELL_CONFIG", "HOOKBELL_STATE_DIR", "HOOKBELL_CA_BUNDLE", "HOOKBELL_LOG_FILE", "NODE_EXTRA_CA_CERTS"} {
		t.Setenv(k, rel(k))
	}
	cmd := deliverCmd("hookbell", "x.json", t.TempDir())
	got := map[string]string{}
	for _, kv := range cmd.Env { // last entry wins, as in exec
		k, v, _ := strings.Cut(kv, "=")
		got[k] = v
	}
	for _, k := range []string{"HOOKBELL_CONFIG", "HOOKBELL_STATE_DIR", "HOOKBELL_CA_BUNDLE", "HOOKBELL_LOG_FILE", "NODE_EXTRA_CA_CERTS"} {
		want, _ := filepath.Abs(rel(k))
		if got[k] != want || !filepath.IsAbs(got[k]) {
			t.Errorf("%s = %q, want %q", k, got[k], want)
		}
	}
}

// selfSignedTLSServer starts a TLS server whose certificate is signed by a
// fresh CA and returns the server and the CA certificate in PEM form.
func selfSignedTLSServer(t *testing.T, h http.Handler) (*httptest.Server, []byte) {
	t.Helper()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Test Root CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}
	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	leafTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "localhost"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames: []string{"localhost"}, IPAddresses: []net.IP{net.ParseIP("127.0.0.1")},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTmpl, caCert, &leafKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(h)
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{leafDER}, PrivateKey: leafKey}}}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})
}

func TestBuiltBinaryRelativeCABundleInConfigDelivers(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the binary")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "hookbell")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	build := exec.Command("go", "build", "-o", bin, "github.com/robbydf/claude-hookbell/cmd/hookbell")
	build.Env = append(os.Environ(), "GOTOOLCHAIN=local", "CGO_ENABLED=0")
	if b, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, b)
	}
	got := make(chan struct{}, 8)
	srv, caPEM := selfSignedTLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "chat.postMessage") {
			select {
			case got <- struct{}{}:
			default:
			}
		}
		_, _ = w.Write([]byte(`{"ok":true,"ts":"1.1","channel":"C1","user_id":"U1"}`))
	}))
	cfgDir := filepath.Join(dir, "cfg")
	if err := os.Mkdir(cfgDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "ca.pem"), caPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	body := "[general]\nenv_overrides = true\nca_bundle = 'ca.pem'\n[noise]\nonly_when_away = false\nrate_limit = \"1000/1m\"\n[channels.slack]\nenabled = true\nmode = \"bot\"\nchannel = \"C1\"\n"
	if err := os.WriteFile(filepath.Join(cfgDir, "config.toml"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	// The detached child may still be writing state when the test ends.
	t.Cleanup(func() {
		for i := 0; i < 100; i++ {
			if os.RemoveAll(filepath.Join(dir, "state")) == nil {
				time.Sleep(200 * time.Millisecond)
				if os.RemoveAll(filepath.Join(dir, "state")) == nil {
					return
				}
			}
			time.Sleep(100 * time.Millisecond)
		}
	})
	other := t.TempDir() // unrelated cwd without ca.pem
	logPath := filepath.Join(dir, "hb.log")
	cmd := exec.Command(bin, "hook", "permission")
	cmd.Dir = other
	cmd.Env = append(os.Environ(),
		"HOOKBELL_CONFIG="+filepath.Join(cfgDir, "config.toml"), "HOOKBELL_STATE_DIR="+filepath.Join(dir, "state"),
		"HOOKBELL_LOG_FILE="+logPath, "HOOKBELL_NO_DETACH=",
		"HOOKBELL_SLACK_API_URL="+srv.URL, "HOOKBELL_SLACK_BOT_TOKEN=xoxb-test-token-123456")
	cmd.Stdin = strings.NewReader(permIn)
	if out, err := cmd.CombinedOutput(); err != nil || len(out) != 0 {
		t.Fatalf("run: err=%v out=%q", err, out)
	}
	select {
	case <-got:
	case <-time.After(10 * time.Second):
		log, _ := os.ReadFile(logPath)
		t.Fatalf("no Slack request within 10s; log:\n%s", log)
	}
}

func TestDeliverCmdExpandsTildeEnv(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Chdir(t.TempDir())
	for _, v := range []string{"~/x.pem", `~\x.pem`} {
		t.Setenv("HOOKBELL_CA_BUNDLE", v)
		cmd := deliverCmd("hookbell", "x.json", t.TempDir())
		got := ""
		for _, kv := range cmd.Env { // last entry wins, as in exec
			if k, val, _ := strings.Cut(kv, "="); strings.EqualFold(k, "HOOKBELL_CA_BUNDLE") {
				got = val
			}
		}
		if want := filepath.Join(home, "x.pem"); got != want {
			t.Errorf("%q -> %q, want %q", v, got, want)
		}
	}
}

func TestBuiltBinaryTildeCABundleEnvDelivers(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the binary")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "hookbell")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	build := exec.Command("go", "build", "-o", bin, "github.com/robbydf/claude-hookbell/cmd/hookbell")
	build.Env = append(os.Environ(), "GOTOOLCHAIN=local", "CGO_ENABLED=0")
	if b, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, b)
	}
	got := make(chan struct{}, 8)
	srv, caPEM := selfSignedTLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "chat.postMessage") {
			select {
			case got <- struct{}{}:
			default:
			}
		}
		_, _ = w.Write([]byte(`{"ok":true,"ts":"1.1","channel":"C1","user_id":"U1"}`))
	}))
	home := filepath.Join(dir, "home")
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "ca.pem"), caPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	cfgDir := filepath.Join(dir, "cfg")
	if err := os.Mkdir(cfgDir, 0o700); err != nil {
		t.Fatal(err)
	}
	body := "[general]\nenv_overrides = true\n[noise]\nonly_when_away = false\nrate_limit = \"1000/1m\"\n[channels.slack]\nenabled = true\nmode = \"bot\"\nchannel = \"C1\"\n"
	if err := os.WriteFile(filepath.Join(cfgDir, "config.toml"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for i := 0; i < 100; i++ {
			if os.RemoveAll(filepath.Join(dir, "state")) == nil {
				time.Sleep(200 * time.Millisecond)
				if os.RemoveAll(filepath.Join(dir, "state")) == nil {
					return
				}
			}
			time.Sleep(100 * time.Millisecond)
		}
	})
	logPath := filepath.Join(dir, "hb.log")
	cmd := exec.Command(bin, "hook", "permission")
	cmd.Dir = t.TempDir()
	cmd.Env = append(os.Environ(), "HOME="+home, "USERPROFILE="+home,
		"HOOKBELL_CONFIG="+filepath.Join(cfgDir, "config.toml"), "HOOKBELL_STATE_DIR="+filepath.Join(dir, "state"),
		"HOOKBELL_CA_BUNDLE=~/ca.pem",
		"HOOKBELL_LOG_FILE="+logPath, "HOOKBELL_NO_DETACH=",
		"HOOKBELL_SLACK_API_URL="+srv.URL, "HOOKBELL_SLACK_BOT_TOKEN=xoxb-test-token-123456")
	cmd.Stdin = strings.NewReader(permIn)
	if out, err := cmd.CombinedOutput(); err != nil || len(out) != 0 {
		t.Fatalf("run: err=%v out=%q", err, out)
	}
	select {
	case <-got:
	case <-time.After(10 * time.Second):
		log, _ := os.ReadFile(logPath)
		t.Fatalf("no Slack request within 10s; log:\n%s", log)
	}
}

func TestBuiltBinaryPathEnvFormsDeliver(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the binary")
	}
	bin := filepath.Join(t.TempDir(), "hookbell")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	build := exec.Command("go", "build", "-o", bin, "github.com/robbydf/claude-hookbell/cmd/hookbell")
	build.Env = append(os.Environ(), "GOTOOLCHAIN=local", "CGO_ENABLED=0")
	if b, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, b)
	}
	got := make(chan struct{}, 8)
	srv, caPEM := selfSignedTLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "chat.postMessage") {
			select {
			case got <- struct{}{}:
			default:
			}
		}
		_, _ = w.Write([]byte(`{"ok":true,"ts":"1.1","channel":"C1","user_id":"U1"}`))
	}))
	const body = "[general]\nenv_overrides = true\n[noise]\nonly_when_away = false\nrate_limit = \"1000/1m\"\n[channels.slack]\nenabled = true\nmode = \"bot\"\nchannel = \"C1\"\n"

	for _, v := range []string{"HOOKBELL_STATE_DIR", "HOOKBELL_CONFIG", "HOOKBELL_LOG_FILE"} {
		for _, form := range []string{"tilde", "rel", "abs"} {
			t.Run(v+"/"+form, func(t *testing.T) {
				for len(got) > 0 {
					<-got
				}
				root := t.TempDir()
				home, cwd, abs := filepath.Join(root, "home"), filepath.Join(root, "cwd"), filepath.Join(root, "abs")
				for _, d := range []string{home, cwd, abs} {
					if err := os.Mkdir(d, 0o700); err != nil {
						t.Fatal(err)
					}
				}
				t.Cleanup(func() {
					for i := 0; i < 100; i++ {
						time.Sleep(100 * time.Millisecond)
						if os.RemoveAll(root) == nil {
							return
						}
					}
				})
				val, want := "", ""
				switch form {
				case "tilde":
					val, want = "~/x", filepath.Join(home, "x")
				case "rel":
					val, want = "x", filepath.Join(cwd, "x")
					if v == "HOOKBELL_STATE_DIR" || v == "HOOKBELL_CONFIG" { // inside the project it would be ignored
						val, want = filepath.Join("..", "abs", "x"), filepath.Join(abs, "x")
					}
				default:
					val, want = filepath.Join(abs, "x"), filepath.Join(abs, "x")
				}
				caPath := filepath.Join(root, "ca.pem")
				if err := os.WriteFile(caPath, caPEM, 0o600); err != nil {
					t.Fatal(err)
				}
				cfgPath, statePath, logPath := filepath.Join(root, "config.toml"), filepath.Join(root, "state"), filepath.Join(root, "hb.log")
				switch v {
				case "HOOKBELL_CONFIG":
					cfgPath = want
				case "HOOKBELL_STATE_DIR":
					statePath = want
				default:
					logPath = want
				}
				if err := os.WriteFile(cfgPath, []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
				env := map[string]string{
					"HOOKBELL_CONFIG": cfgPath, "HOOKBELL_STATE_DIR": statePath, "HOOKBELL_LOG_FILE": logPath,
					"HOOKBELL_CA_BUNDLE": caPath, "HOOKBELL_DEBUG": "1",
				}
				env[v] = val
				cmd := exec.Command(bin, "hook", "permission")
				cmd.Dir = cwd
				cmd.Env = append(os.Environ(), "HOME="+home, "USERPROFILE="+home, "HOOKBELL_NO_DETACH=",
					"HOOKBELL_SLACK_API_URL="+srv.URL, "HOOKBELL_SLACK_BOT_TOKEN=xoxb-test-token-123456")
				for k, x := range env {
					cmd.Env = append(cmd.Env, k+"="+x)
				}
				cmd.Stdin = strings.NewReader(permIn)
				if out, err := cmd.CombinedOutput(); err != nil || len(out) != 0 {
					t.Fatalf("run: err=%v out=%q", err, out)
				}
				select {
				case <-got:
				case <-time.After(10 * time.Second):
					l, _ := os.ReadFile(logPath)
					t.Fatalf("no Slack request within 10s; log:\n%s", l)
				}
				// State and log land at the expected absolute locations.
				deadline := time.Now().Add(10 * time.Second)
				for {
					okState := false
					if es, err := os.ReadDir(statePath); err == nil && len(es) > 0 {
						okState = true
					}
					_, lerr := os.Stat(logPath)
					if v != "HOOKBELL_LOG_FILE" {
						lerr = nil // log location is only asserted for its own case
					}
					if okState && lerr == nil {
						return
					}
					if time.Now().After(deadline) {
						t.Fatalf("state dir %s populated=%v, log err=%v", statePath, okState, lerr)
					}
					time.Sleep(100 * time.Millisecond)
				}
			})
		}
	}
}
