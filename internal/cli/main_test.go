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
	os.Exit(m.Run())
}
