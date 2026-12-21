package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/robbydf/claude-hookbell/internal/config"
	"github.com/robbydf/claude-hookbell/internal/install"
	"github.com/robbydf/claude-hookbell/internal/state"
)

func stopJSON(session, extra string) string {
	return `{"session_id":"` + session + `","hook_event_name":"Stop","last_assistant_message":"done"` + extra + `}`
}

func sentCount(f *fakes) int { return len(f.slack) + len(f.tg) }

func TestFinishedSkippedClaudeNonInteractive(t *testing.T) {
	f := setup(t, "")
	t.Setenv("CLAUDE_CODE_ENTRYPOINT", "sdk-cli")
	code, out := hook(t, "finished", stopJSON("n1", ""))
	if code != 0 || out != "" {
		t.Fatalf("code=%d stdout=%q", code, out)
	}
	if sentCount(f) != 0 {
		t.Fatal("finished sent for a non-interactive run")
	}
	log, _ := os.ReadFile(filepath.Join(filepath.Dir(os.Getenv("HOOKBELL_CONFIG")), "hb.log"))
	if !strings.Contains(string(log), "automated") || !strings.Contains(string(log), "non-interactive") {
		t.Errorf("log: %s", log)
	}
	st, _ := state.OpenDefault().Read()
	if len(st.Dedupe) != 0 || len(st.Sends) != 0 {
		t.Errorf("skipped stop touched state: %+v", st)
	}
}

func TestFinishedSkippedClaudeUnattended(t *testing.T) {
	f := setup(t, "")
	t.Setenv("CLAUDE_CODE_SESSION_ATTENDED", "0")
	hook(t, "finished", stopJSON("u1", ""))
	if sentCount(f) != 0 {
		t.Fatal("finished sent for an unattended run")
	}
}

func TestFinishedSentClaudeInteractive(t *testing.T) {
	f := setup(t, "")
	t.Setenv("CLAUDE_CODE_ENTRYPOINT", "cli")
	hook(t, "finished", stopJSON("i1", ""))
	if len(f.slack) != 1 || len(f.tg) != 1 {
		t.Fatalf("cli: slack=%d tg=%d", len(f.slack), len(f.tg))
	}
	t.Setenv("CLAUDE_CODE_ENTRYPOINT", "remote_mobile")
	t.Setenv("CLAUDE_CODE_SESSION_ATTENDED", "1")
	hook(t, "finished", stopJSON("i2", ""))
	if len(f.slack) != 2 || len(f.tg) != 2 {
		t.Fatalf("remote_mobile: slack=%d tg=%d", len(f.slack), len(f.tg))
	}
}

func TestFinishedSkippedClaudeAgentID(t *testing.T) {
	f := setup(t, "")
	hook(t, "finished", stopJSON("a1s", `,"agent_id":"a1"`))
	if sentCount(f) != 0 {
		t.Fatal("finished sent for a subagent Stop")
	}
	hook(t, "finished", stopJSON("a2s", `,"agent_type":"reviewer"`))
	if len(f.slack) != 1 || len(f.tg) != 1 {
		t.Fatalf("agent_type only: slack=%d tg=%d", len(f.slack), len(f.tg))
	}
}

func TestFinishedAutomatedSettingOff(t *testing.T) {
	f := setup(t, "skip_finished_automated = false")
	t.Setenv("CLAUDE_CODE_ENTRYPOINT", "sdk-cli")
	hook(t, "finished", stopJSON("off1", ""))
	if len(f.slack) != 1 || len(f.tg) != 1 {
		t.Fatalf("slack=%d tg=%d", len(f.slack), len(f.tg))
	}
}

func TestPermissionStillSentNonInteractive(t *testing.T) {
	f := setup(t, "")
	t.Setenv("CLAUDE_CODE_ENTRYPOINT", "sdk-cli")
	code, out := hook(t, "permission", permIn)
	if code != 0 || out != "" {
		t.Fatalf("code=%d stdout=%q", code, out)
	}
	if len(f.slack) != 1 || len(f.tg) != 1 {
		t.Fatalf("slack=%d tg=%d", len(f.slack), len(f.tg))
	}
}

func copilotStop(t *testing.T, id string) {
	t.Helper()
	code, out := hookArgs(t, stopJSON(id, ""), "--host", "copilot", "finished")
	if code != 0 || out != "" {
		t.Fatalf("code=%d stdout=%q", code, out)
	}
}

func TestCopilotSubagentFinishedSkipped(t *testing.T) {
	f := setup(t, "")
	hookArgs(t, `{"sessionId":"top","hook_event_name":"SessionStart","cwd":"/x"}`, "--host", "copilot", "session-start")
	copilotStop(t, "top")
	if len(f.slack) != 1 || len(f.tg) != 1 {
		t.Fatalf("top: slack=%d tg=%d", len(f.slack), len(f.tg))
	}
	copilotStop(t, "child")
	if len(f.slack) != 1 || len(f.tg) != 1 {
		t.Fatalf("child: slack=%d tg=%d", len(f.slack), len(f.tg))
	}
	st, _ := state.OpenDefault().Read()
	if !st.CopilotSessionKnown("top") || st.CopilotSessionKnown("child") {
		t.Errorf("sessions: %+v", st.CopilotSessions)
	}

	hookArgs(t, `{"session_id":"top2","hook_event_name":"SessionStart"}`, "--host", "copilot", "session-start")
	copilotStop(t, "top2")
	if len(f.slack) != 2 || len(f.tg) != 2 {
		t.Fatalf("top2: slack=%d tg=%d", len(f.slack), len(f.tg))
	}
	st, _ = state.OpenDefault().Read()
	if !st.CopilotSessionKnown("top2") {
		t.Errorf("snake_case session not recorded: %+v", st.CopilotSessions)
	}
}

func TestCopilotTurnStartDoesNotAddUnknown(t *testing.T) {
	setup(t, "")
	hookArgs(t, `{"sessionId":"top","hook_event_name":"SessionStart"}`, "--host", "copilot", "session-start")
	// Age the record so a refresh is observable.
	old := time.Now().Add(-time.Hour)
	if err := state.OpenDefault().Update(func(s *state.State) error {
		s.CopilotSessions["top"] = old
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	hookArgs(t, `{"sessionId":"child","prompt":"x"}`, "--host", "copilot", "turn-start")
	st, _ := state.OpenDefault().Read()
	if st.CopilotSessionKnown("child") {
		t.Error("turn-start added an unknown session")
	}
	hookArgs(t, `{"sessionId":"top","prompt":"x"}`, "--host", "copilot", "turn-start")
	st, _ = state.OpenDefault().Read()
	if !st.CopilotSessions["top"].After(old) {
		t.Errorf("turn-start did not refresh top: %v", st.CopilotSessions["top"])
	}
}

func TestCopilotNoSessionStartEvidence(t *testing.T) {
	f := setup(t, "")
	copilotStop(t, "child")
	if len(f.slack) != 1 || len(f.tg) != 1 {
		t.Fatalf("no evidence: slack=%d tg=%d", len(f.slack), len(f.tg))
	}
	if err := state.OpenDefault().Update(func(s *state.State) error {
		s.CopilotSessionStartSeen = time.Now().Add(-8 * 24 * time.Hour)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	copilotStop(t, "child2")
	if len(f.slack) != 2 || len(f.tg) != 2 {
		t.Fatalf("stale evidence: slack=%d tg=%d", len(f.slack), len(f.tg))
	}
}

func TestCopilotCloudAgentSkipped(t *testing.T) {
	f := setup(t, "")
	t.Setenv("COPILOT_AGENT_JOB_ID", "j1")
	copilotStop(t, "cloud")
	if sentCount(f) != 0 {
		t.Fatal("finished sent for a Copilot cloud agent run")
	}
}

func TestClaudeSessionStartNotRecordedAsCopilot(t *testing.T) {
	setup(t, "")
	hook(t, "session-start", `{"session_id":"cs","hook_event_name":"SessionStart"}`)
	st, _ := state.OpenDefault().Read()
	if len(st.CopilotSessions) != 0 || !st.CopilotSessionStartSeen.IsZero() {
		t.Errorf("claude session recorded as copilot: %+v", st)
	}
}

func TestDoctorAutomated(t *testing.T) {
	now := time.Now()
	run := func(cfg config.Config, snap state.State) string {
		var buf bytes.Buffer
		doctorAutomated(&report{w: &buf}, cfg, snap, now)
		return buf.String()
	}
	on := config.Defaults()
	on.Noise.SkipFinishedAutomated = true

	home := t.TempDir()
	t.Setenv("COPILOT_HOME", home)
	fresh := state.State{CopilotSessionStartSeen: now.Add(-time.Hour)}

	// Home exists but no hookbell hooks: silent.
	if out := run(on, fresh); out != "" {
		t.Errorf("no hooks: %q", out)
	}

	path, err := install.CopilotPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := install.InstallCopilot(path, "hookbell", false, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if out := run(on, fresh); !strings.Contains(out, "✓ copilot: subagent Done filter active") {
		t.Errorf("fresh: %q", out)
	}
	if out := run(on, state.State{}); !strings.Contains(out, "! copilot: no Copilot SessionStart recorded in the last 7 days") {
		t.Errorf("zero: %q", out)
	}
	off := on
	off.Noise.SkipFinishedAutomated = false
	if out := run(off, fresh); strings.Contains(out, "copilot:") {
		t.Errorf("option off: %q", out)
	}
	t.Setenv("COPILOT_HOME", filepath.Join(home, "missing"))
	if out := run(on, fresh); out != "" {
		t.Errorf("missing home: %q", out)
	}
}
