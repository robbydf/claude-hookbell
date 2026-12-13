package slack

import (
	"strings"
	"testing"

	"github.com/robbydf/claude-hookbell/internal/channel"
	"github.com/robbydf/claude-hookbell/internal/event"
)

func TestRenderApp(t *testing.T) {
	copilot := channel.Fields(event.Alert{Kind: event.KindPermission, Project: "p", Branch: "b", Host: event.HostCopilot}, channel.LevelMinimal)
	text, fallback := Render(copilot)
	if !strings.Contains(text, "Project: p\nApp: Copilot\nBranch: b") {
		t.Errorf("copilot text = %q, want App line between Project and Branch", text)
	}

	claude := channel.Fields(event.Alert{Kind: event.KindPermission, Project: "p", Branch: "b"}, channel.LevelMinimal)
	ctext, cfallback := Render(claude)
	if strings.Contains(ctext, "App:") {
		t.Errorf("claude text = %q, want no App line", ctext)
	}
	if fallback != cfallback {
		t.Errorf("fallback differs by host: copilot %q, claude %q", fallback, cfallback)
	}
}
