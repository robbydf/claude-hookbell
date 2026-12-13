package telegram

import (
	"strings"
	"testing"

	"github.com/robbydf/claude-hookbell/internal/channel"
	"github.com/robbydf/claude-hookbell/internal/event"
)

func TestRenderApp(t *testing.T) {
	copilot := channel.Fields(event.Alert{Kind: event.KindPermission, Project: "p", Branch: "b", Host: event.HostCopilot}, channel.LevelMinimal)
	text := Render(copilot)
	if !strings.Contains(text, "Project: p\nApp: Copilot\nBranch: b") {
		t.Errorf("copilot text = %q, want App line between Project and Branch", text)
	}

	claude := channel.Fields(event.Alert{Kind: event.KindPermission, Project: "p", Branch: "b"}, channel.LevelMinimal)
	if ctext := Render(claude); strings.Contains(ctext, "App:") {
		t.Errorf("claude text = %q, want no App line", ctext)
	}
}
