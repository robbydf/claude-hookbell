package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/robbydf/claude-hookbell/internal/event"
	"github.com/robbydf/claude-hookbell/internal/state"
)

func copilotFixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "event", "testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// hookArgs runs `hookbell hook <args...>` and returns exit code and stdout.
func hookArgs(t *testing.T, stdin string, args ...string) (int, string) {
	t.Helper()
	var out, errb bytes.Buffer
	code := Run(append([]string{"hook"}, args...), strings.NewReader(stdin), &out, &errb)
	if errb.Len() != 0 {
		t.Errorf("stderr not empty: %q", errb.String())
	}
	return code, out.String()
}

func stateFile(t *testing.T) (string, []byte, time.Time) {
	t.Helper()
	p := filepath.Join(os.Getenv("HOOKBELL_STATE_DIR"), "state.json")
	b, err := os.ReadFile(p)
	if err != nil {
		return p, nil, time.Time{}
	}
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	return p, b, fi.ModTime()
}

func TestHookHostFlagParsing(t *testing.T) {
	perm := copilotFixture(t, "copilot_notification_permission.json")
	for _, args := range [][]string{
		{"--host", "copilot", "permission"},
		{"permission", "--host", "copilot"},
		{"--host", "claude", "--host", "copilot", "permission"},
	} {
		f := setup(t, "")
		code, out := hookArgs(t, perm, args...)
		if code != 0 || out != "" {
			t.Fatalf("%v: code=%d stdout=%q", args, code, out)
		}
		if len(f.slack) != 1 || !strings.Contains(f.slack[0], "App: Copilot") {
			t.Errorf("%v: want one copilot alert, slack=%v", args, f.slack)
		}
	}
	f := setup(t, "")
	code, out := hookArgs(t, perm, "permission", "--host")
	if code != 0 || out != "" || len(f.slack) != 0 || len(f.tg) != 0 {
		t.Errorf("trailing --host: code=%d stdout=%q slack=%d", code, out, len(f.slack))
	}
}

func TestHookUnknownHost(t *testing.T) {
	f := setup(t, "")
	logPath := filepath.Join(t.TempDir(), "x.log")
	t.Setenv("HOOKBELL_LOG_FILE", logPath)
	code, out := hookArgs(t, permIn, "--host", "nope", "permission")
	if code != 0 || out != "" || len(f.slack) != 0 || len(f.tg) != 0 {
		t.Fatalf("code=%d stdout=%q slack=%d tg=%d", code, out, len(f.slack), len(f.tg))
	}
	b, _ := os.ReadFile(logPath)
	if !strings.Contains(string(b), "unknown host") {
		t.Errorf("error not logged: %q", b)
	}
}

func TestCopilotPermissionAlert(t *testing.T) {
	f := setup(t, "")
	code, out := hookArgs(t, copilotFixture(t, "copilot_notification_permission.json"), "--host", "copilot", "permission")
	if code != 0 || out != "" {
		t.Fatalf("code=%d stdout=%q", code, out)
	}
	if len(f.slack) != 1 || !strings.Contains(f.slack[0], "App: Copilot") {
		t.Fatalf("slack=%v", f.slack)
	}
	if len(f.tg) != 1 || !strings.Contains(f.tg[0], "App: Copilot") {
		t.Errorf("telegram=%v", f.tg)
	}
}

func TestCopilotIdleAndPlanIgnored(t *testing.T) {
	f := setup(t, "")
	for _, kind := range []string{"idle", "plan"} {
		code, out := hookArgs(t, copilotFixture(t, "copilot_notification_permission.json"), "--host", "copilot", kind)
		if code != 0 || out != "" {
			t.Errorf("%s: code=%d stdout=%q", kind, code, out)
		}
	}
	if len(f.slack) != 0 || len(f.tg) != 0 {
		t.Errorf("sent: slack=%d tg=%d", len(f.slack), len(f.tg))
	}
}

func TestCopilotRespondNoop(t *testing.T) {
	f := setup(t, repliesOn)
	in := `{"session_id":"cop-1","cwd":"/tmp/p","hook_event_name":"PermissionRequest","tool_name":"bash","tool_input":{"command":"ls"}}`
	code, out := hookArgs(t, in, "--host", "copilot", "respond")
	if code != 0 || out != "" || len(f.slack) != 0 || len(f.tg) != 0 {
		t.Fatalf("code=%d stdout=%q slack=%d tg=%d", code, out, len(f.slack), len(f.tg))
	}
	st, err := state.OpenDefault().Read()
	if err != nil {
		t.Fatal(err)
	}
	if !st.RespondSeen.IsZero() {
		t.Errorf("RespondSeen written: %v", st.RespondSeen)
	}
}

// accountEnv sets up an account, the email display and a transcript holding a
// custom-title record, and returns the transcript path.
func accountEnv(t *testing.T) string {
	t.Helper()
	useAccountFile(t)
	t.Setenv("HOOKBELL_SHOW_ACCOUNT", "email")
	t.Setenv("HOOKBELL_MIN_TASK_DURATION", "0")
	p := filepath.Join(t.TempDir(), "t.jsonl")
	if err := os.WriteFile(p, []byte(`{"type":"custom-title","customTitle":"Titled Session"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func stopInput(session, transcript string) string {
	b, _ := json.Marshal(map[string]string{"session_id": session, "cwd": "/tmp/proj",
		"hook_event_name": "Stop", "transcript_path": transcript})
	return string(b)
}

func TestCopilotFinishedNoClaudeExtras(t *testing.T) {
	f := setup(t, "")
	tp := accountEnv(t)
	code, out := hookArgs(t, stopInput("cl-1", tp), "finished")
	if code != 0 || out != "" || len(f.slack) != 1 {
		t.Fatalf("claude control: code=%d stdout=%q slack=%d", code, out, len(f.slack))
	}
	if !strings.Contains(f.slack[0], testEmail) || !strings.Contains(f.slack[0], "Titled Session") {
		t.Fatalf("claude control lacks account or title: %s", f.slack[0])
	}
	code, out = hookArgs(t, stopInput("cop-1", tp), "--host", "copilot", "finished")
	if code != 0 || out != "" || len(f.slack) != 2 {
		t.Fatalf("copilot: code=%d stdout=%q slack=%d", code, out, len(f.slack))
	}
	if !strings.Contains(f.slack[1], "App: Copilot") {
		t.Errorf("no App line: %s", f.slack[1])
	}
	if strings.Contains(f.slack[1], testEmail) || strings.Contains(f.slack[1], "Titled Session") {
		t.Errorf("claude extras on copilot alert: %s", f.slack[1])
	}
}

func TestCopilotNotSuppressedByClaudeRespond(t *testing.T) {
	f := setup(t, repliesOn)
	if err := state.OpenDefault().Update(func(s *state.State) error { s.RespondSeen = time.Now(); return nil }); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOOKBELL_DEDUPE_WINDOW", "0s")
	hookArgs(t, copilotFixture(t, "copilot_notification_permission.json"), "--host", "copilot", "permission")
	if len(f.slack) != 1 {
		t.Fatalf("copilot permission suppressed: slack=%d", len(f.slack))
	}
	hookArgs(t, copilotFixture(t, "copilot_pretooluse_askuser.json"), "--host", "copilot", "question")
	if len(f.slack) != 2 {
		t.Fatalf("copilot question suppressed: slack=%d", len(f.slack))
	}
	hook(t, "permission", permIn)
	if len(f.slack) != 2 {
		t.Errorf("claude permission must still be suppressed: slack=%d", len(f.slack))
	}
}

func TestCopilotHeldQuestionCancelledByToolDone(t *testing.T) {
	e := newHoldEnv(t, 1000)
	t.Setenv("HOOKBELL_HOLD_WHILE_ACTIVE_TIMEOUT", "5m")
	t.Setenv("HOOKBELL_DEDUPE_WINDOW", "0s")
	q := copilotFixture(t, "copilot_pretooluse_askuser.json")
	in, err := event.AdapterFor(event.HostCopilot).Parse(strings.NewReader(q))
	if err != nil {
		t.Fatal(err)
	}
	a := event.Build(event.KindQuestion, in, e.clock)
	e.onTick = func(n int) {
		if n == 1 {
			code, out := hookArgs(t, copilotFixture(t, "copilot_posttooluse.json"), "--host", "copilot", "tool-done")
			if code != 0 || out != "" {
				t.Errorf("tool-done code=%d stdout=%q", code, out)
			}
		}
	}
	e.deliver(spool{Alert: a, Tool: "AskUserQuestion"}, true)
	if len(e.f.slack) != 0 || len(e.f.tg) != 0 {
		t.Errorf("held question sent after tool-done: slack=%d", len(e.f.slack))
	}
	if e.sleeps > 3 {
		t.Errorf("hold kept polling: %d", e.sleeps)
	}
}

func TestCopilotToolDoneNoStateWrite(t *testing.T) {
	setup(t, repliesOn)
	// Create the state file first so there is something to compare.
	if err := state.OpenDefault().Update(func(s *state.State) error { s.RespondSeen = time.Now(); return nil }); err != nil {
		t.Fatal(err)
	}
	_, before, mt := stateFile(t)
	if before == nil {
		t.Fatal("no state file")
	}
	time.Sleep(20 * time.Millisecond)
	in := `{"session_id":"cop-1","hook_event_name":"PostToolUse","tool_name":"bash","tool_input":{"command":"ls"}}`
	code, out := hookArgs(t, in, "--host", "copilot", "tool-done")
	if code != 0 || out != "" {
		t.Fatalf("code=%d stdout=%q", code, out)
	}
	_, after, mt2 := stateFile(t)
	if !bytes.Equal(before, after) || !mt.Equal(mt2) {
		t.Errorf("state file changed (mtime %v -> %v)", mt, mt2)
	}
}

func TestCopilotDeliverCarriesHost(t *testing.T) {
	f := setup(t, "")
	tp := accountEnv(t)
	in, err := event.AdapterFor(event.HostCopilot).Parse(strings.NewReader(stopInput("cop-1", tp)))
	if err != nil {
		t.Fatal(err)
	}
	a := event.Build(event.KindFinished, in, time.Now())
	if a.Host != event.HostCopilot {
		t.Fatalf("alert host = %q", a.Host)
	}
	dir := spoolDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(spool{Alert: a, TranscriptPath: tp})
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "copilot-spool.json")
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	code, out := hookArgs(t, "", "--deliver", p)
	if code != 0 || out != "" {
		t.Fatalf("code=%d stdout=%q", code, out)
	}
	if len(f.slack) != 1 || !strings.Contains(f.slack[0], "App: Copilot") {
		t.Fatalf("slack=%v", f.slack)
	}
	if strings.Contains(f.slack[0], testEmail) || strings.Contains(f.slack[0], "Titled Session") {
		t.Errorf("claude extras on copilot alert: %s", f.slack[0])
	}
}

// drainProbe records whether it was read to EOF.
type drainProbe struct {
	r    *strings.Reader
	done bool
}

func (d *drainProbe) Read(p []byte) (int, error) {
	n, err := d.r.Read(p)
	if err != nil {
		d.done = true
	}
	return n, err
}

func TestCopilotBadConfigDrainsStdin(t *testing.T) {
	setup(t, "")
	t.Setenv("HOOKBELL_CONFIG", filepath.Join(t.TempDir(), "bad.toml"))
	if err := os.WriteFile(os.Getenv("HOOKBELL_CONFIG"), []byte("not = [valid"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"permission", "finished", "respond"} {
		d := &drainProbe{r: strings.NewReader(strings.Repeat("x", 100))}
		var out, errb bytes.Buffer
		code := Run([]string{"hook", "--host", "copilot", kind}, d, &out, &errb)
		if code != 0 || out.Len() != 0 || !d.done {
			t.Errorf("%s: code=%d stdout=%q drained=%v", kind, code, out.String(), d.done)
		}
	}
}

func TestCopilotHookErrorsExitZero(t *testing.T) {
	f := setup(t, repliesOn)
	for _, kind := range []string{"permission", "question", "finished", "turn-start", "session-start", "tool-done", "respond"} {
		for _, stdin := range []string{"{not json", ""} {
			code, out := hookArgs(t, stdin, "--host", "copilot", kind)
			if code != 0 || out != "" {
				t.Errorf("%s %q: code=%d stdout=%q", kind, stdin, code, out)
			}
		}
	}
	if len(f.slack) != 0 || len(f.tg) != 0 {
		t.Errorf("alerts sent for bad input: slack=%d", len(f.slack))
	}
}

func TestCopilotNativeAskUserQuestion(t *testing.T) {
	f := setup(t, "")
	code, _ := hookArgs(t, copilotFixture(t, "copilot_pretooluse_askuser_native.json"), "--host", "copilot", "question")
	if code != 0 {
		t.Fatalf("code=%d", code)
	}
	if len(f.slack) != 1 || !strings.Contains(f.slack[0], "Which DB?") || !strings.Contains(f.slack[0], "App: Copilot") {
		t.Fatalf("slack=%v", f.slack)
	}
}
