package event

import (
	"fmt"
	"io"
)

// Host identifies the coding agent app that invoked a hook.
type Host string

// Known hosts. The claude adapter leaves HookInput.Host and Alert.Host empty so
// Claude alerts serialise exactly as they always have.
const (
	HostClaude  Host = "claude"
	HostCopilot Host = "copilot"
)

// ParseHost maps a --host flag value to a Host. The empty string means Claude.
func ParseHost(s string) (Host, error) {
	switch s {
	case "", string(HostClaude):
		return HostClaude, nil
	case string(HostCopilot):
		return HostCopilot, nil
	}
	return "", fmt.Errorf("unknown host %q (want claude or copilot)", s)
}

// Label is the human-readable app name shown in alerts. It is empty for
// Claude so Claude alerts are unchanged.
func (h Host) Label() string {
	if h == HostCopilot {
		return "Copilot"
	}
	return ""
}

// SupportsKind reports whether the host can produce alerts of kind k.
// Copilot has no main-agent idle signal and no plan-mode tool.
func (h Host) SupportsKind(k Kind) bool {
	if h == HostCopilot {
		return k != KindIdle && k != KindPlan
	}
	return true
}

// Adapter turns one host's hook stdin JSON into a HookInput.
type Adapter interface {
	Host() Host
	Parse(r io.Reader) (HookInput, error)
}

// AdapterFor returns the adapter for h. Unknown hosts get the Claude adapter.
func AdapterFor(h Host) Adapter {
	if h == HostCopilot {
		return copilotAdapter{}
	}
	return claudeAdapter{}
}
