//go:build !windows && !darwin && !linux

package idle

// Detect reports idle detection as unavailable on this OS.
func Detect() Detector { return unavailable{} }
