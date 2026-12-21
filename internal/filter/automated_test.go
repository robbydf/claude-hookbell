package filter

import (
	"testing"
	"time"

	"github.com/robbydf/claude-hookbell/internal/event"
	"github.com/robbydf/claude-hookbell/internal/state"
)

func TestAutomated(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	mk := func(seen time.Time) state.State {
		return state.State{CopilotSessionStartSeen: seen, CopilotSessions: map[string]time.Time{"top": now}}
	}
	fresh := mk(now.Add(-time.Hour))
	stale := mk(now.Add(-8 * 24 * time.Hour))
	edgeIn := mk(now.Add(-state.CopilotStartFresh + time.Nanosecond))
	edgeOut := mk(now.Add(-state.CopilotStartFresh))
	var empty state.State
	C, P := event.HostClaude, event.HostCopilot
	tests := []struct {
		name string
		h    event.Host
		in   event.HookInput
		env  map[string]string
		st   state.State
		want string
	}{
		{"plain", C, event.HookInput{SessionID: "s"}, nil, empty, ""},
		{"agent id", C, event.HookInput{AgentID: "a1"}, nil, empty, "subagent"},
		{"sdk-cli", C, event.HookInput{}, map[string]string{"CLAUDE_CODE_ENTRYPOINT": "sdk-cli"}, empty, "non-interactive"},
		{"sdk-ts trimmed upper", C, event.HookInput{}, map[string]string{"CLAUDE_CODE_ENTRYPOINT": " SDK-TS "}, empty, "non-interactive"},
		{"sdk-py", C, event.HookInput{}, map[string]string{"CLAUDE_CODE_ENTRYPOINT": "sdk-py"}, empty, "non-interactive"},
		{"github action", C, event.HookInput{}, map[string]string{"CLAUDE_CODE_ENTRYPOINT": "claude-code-github-action"}, empty, "non-interactive"},
		{"cli", C, event.HookInput{}, map[string]string{"CLAUDE_CODE_ENTRYPOINT": "cli"}, empty, ""},
		{"remote_mobile attended", C, event.HookInput{}, map[string]string{"CLAUDE_CODE_ENTRYPOINT": "remote_mobile", "CLAUDE_CODE_SESSION_ATTENDED": "1"}, empty, ""},
		{"attended 0", C, event.HookInput{}, map[string]string{"CLAUDE_CODE_SESSION_ATTENDED": "0"}, empty, "non-interactive"},
		{"attended false", C, event.HookInput{}, map[string]string{"CLAUDE_CODE_SESSION_ATTENDED": "false"}, empty, ""},
		{"claude ignores job id", C, event.HookInput{}, map[string]string{"COPILOT_AGENT_JOB_ID": "j1"}, empty, ""},
		{"claude ignores copilot state", C, event.HookInput{SessionID: "never"}, nil, fresh, ""},
		{"copilot top", P, event.HookInput{SessionID: "top"}, nil, fresh, ""},
		{"copilot child", P, event.HookInput{SessionID: "child"}, nil, fresh, "copilot-subagent"},
		{"copilot empty id", P, event.HookInput{SessionID: ""}, nil, fresh, ""},
		{"copilot stale", P, event.HookInput{SessionID: "child"}, nil, stale, ""},
		{"copilot just inside 7d", P, event.HookInput{SessionID: "child"}, nil, edgeIn, "copilot-subagent"},
		{"copilot exactly 7d", P, event.HookInput{SessionID: "child"}, nil, edgeOut, ""},
		{"copilot empty state", P, event.HookInput{SessionID: "child"}, nil, empty, ""},
		{"copilot cloud agent", P, event.HookInput{SessionID: "top"}, map[string]string{"COPILOT_AGENT_JOB_ID": "j1"}, fresh, "copilot-cloud-agent"},
		{"copilot blank job id", P, event.HookInput{SessionID: "top"}, map[string]string{"COPILOT_AGENT_JOB_ID": "  "}, fresh, ""},
		{"copilot ignores claude signals", P, event.HookInput{AgentID: "a1", SessionID: "top"}, map[string]string{"CLAUDE_CODE_ENTRYPOINT": "sdk-cli"}, fresh, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := Automated(tc.h, tc.in, func(k string) string { return tc.env[k] }, tc.st, now)
			if got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestAutomatedNilGetenv(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	if got := Automated(event.HostClaude, event.HookInput{}, nil, state.State{}, now); got != "" {
		t.Errorf("got %q, want empty", got)
	}
}
