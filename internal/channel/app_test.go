package channel

import (
	"testing"

	"github.com/robbydf/claude-hookbell/internal/event"
)

func TestFieldsApp(t *testing.T) {
	for _, lvl := range []Level{LevelMinimal, LevelSummary, LevelFull} {
		copilot := Fields(event.Alert{Kind: event.KindPermission, Host: event.HostCopilot}, lvl)
		if copilot.App != "Copilot" {
			t.Errorf("level %s: copilot App = %q, want Copilot", lvl, copilot.App)
		}
		claude := Fields(event.Alert{Kind: event.KindPermission, Host: ""}, lvl)
		if claude.App != "" {
			t.Errorf("level %s: claude App = %q, want empty", lvl, claude.App)
		}
	}
}
