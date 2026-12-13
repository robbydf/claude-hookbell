package event

import "io"

// claudeAdapter parses Claude Code hook input. It leaves Host empty so Claude
// alerts serialise byte-identically to before hosts existed.
type claudeAdapter struct{}

func (claudeAdapter) Host() Host { return HostClaude }

func (claudeAdapter) Parse(r io.Reader) (HookInput, error) { return ParseInput(r) }
