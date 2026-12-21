package filter

import (
	"strings"
	"time"

	"github.com/robbydf/claude-hookbell/internal/event"
	"github.com/robbydf/claude-hookbell/internal/state"
)

// Automated reports why a Stop hook comes from an automated run nobody is
// waiting on, or "" when it does not (or when unsure: it fails open).
//
// Reasons, evaluated in this order per host:
//
//	Claude:  "subagent" (HookInput.AgentID set), "non-interactive"
//	         (CLAUDE_CODE_ENTRYPOINT is sdk-cli, sdk-ts, sdk-py or
//	         claude-code-github-action, or CLAUDE_CODE_SESSION_ATTENDED is "0")
//	Copilot: "copilot-cloud-agent" (COPILOT_AGENT_JOB_ID set), then
//	         "copilot-subagent" (a Copilot SessionStart was seen within
//	         state.CopilotStartFresh, yet this session id never had one)
//
// The env var values are undocumented; verified on Claude Code 2.1.x and
// Copilot CLI 1.0.63. Automated is pure: env comes from getenv (nil reads as
// empty) and time from now.
func Automated(h event.Host, in event.HookInput, getenv func(string) string, st state.State, now time.Time) string {
	env := func(k string) string {
		if getenv == nil {
			return ""
		}
		return strings.TrimSpace(getenv(k))
	}
	if h == event.HostCopilot {
		if env("COPILOT_AGENT_JOB_ID") != "" {
			return "copilot-cloud-agent"
		}
		if in.SessionID != "" && !st.CopilotSessionStartSeen.IsZero() &&
			now.Sub(st.CopilotSessionStartSeen) < state.CopilotStartFresh &&
			!st.CopilotSessionKnown(in.SessionID) {
			return "copilot-subagent"
		}
		return ""
	}
	if in.AgentID != "" {
		return "subagent"
	}
	switch strings.ToLower(env("CLAUDE_CODE_ENTRYPOINT")) {
	case "sdk-cli", "sdk-ts", "sdk-py", "claude-code-github-action":
		return "non-interactive"
	}
	if env("CLAUDE_CODE_SESSION_ATTENDED") == "0" {
		return "non-interactive"
	}
	return ""
}
