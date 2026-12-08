//go:build windows

package cli

import "os"

// Only os.Interrupt can be caught on Windows; a hook that is terminated
// there gets no chance to clean up (see docs/limitations.md, Known limitations).
var termSignals = []os.Signal{os.Interrupt}
