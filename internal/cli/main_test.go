package cli

import (
	"os"
	"strings"
	"testing"
)

// TestMain removes ambient HOOKBELL_* variables so tests never depend on the
// developer's shell; tests set what they need with t.Setenv.
func TestMain(m *testing.M) {
	for _, kv := range os.Environ() {
		if k, _, _ := strings.Cut(kv, "="); strings.HasPrefix(strings.ToUpper(k), "HOOKBELL_") {
			_ = os.Unsetenv(k)
		}
	}
	// Automation markers leak in when the suite runs inside Claude Code (-p
	// sets them) or a Copilot cloud agent, and would suppress Done alerts the
	// tests expect.
	for _, k := range []string{"CLAUDE_CODE_ENTRYPOINT", "CLAUDE_CODE_SESSION_ATTENDED", "COPILOT_AGENT_JOB_ID"} {
		_ = os.Unsetenv(k)
	}
	os.Exit(m.Run())
}
