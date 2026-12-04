package install

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBackupNeverOverwritten(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "settings.json")
	orig := `{"model": "opus"}` + "\n"
	if err := os.WriteFile(p, []byte(orig), 0o600); err != nil {
		t.Fatal(err)
	}
	// Install then uninstall in the same second, repeatedly.
	for i := 0; i < 3; i++ {
		if err := Install(p, "hookbell", false, nil); err != nil {
			t.Fatal(err)
		}
		if err := Uninstall(p, false, nil); err != nil {
			t.Fatal(err)
		}
	}
	baks, _ := filepath.Glob(p + ".hookbell-backup-*")
	if len(baks) != 6 {
		t.Fatalf("want 6 distinct backups, got %v", baks)
	}
	found := false
	for _, b := range baks {
		if d, _ := os.ReadFile(b); string(d) == orig {
			found = true
		}
	}
	if !found {
		t.Fatal("original settings lost")
	}
}

func TestStaleHandlersPruned(t *testing.T) {
	doc := `{"hooks":{"Notification":[{"matcher":"old_matcher","hooks":[{"type":"command","command":"hookbell hook permission"},{"type":"command","command":"mine.sh"}]}],
"Stop":[{"hooks":[{"type":"command","command":"hookbell hook finished"}]},{"hooks":[{"type":"command","command":"hookbell hook finished"}]}]}}`
	out, changed, err := Merge([]byte(doc), "hookbell")
	if err != nil || !changed {
		t.Fatal(err, changed)
	}
	s := string(out)
	if !strings.Contains(s, "mine.sh") {
		t.Errorf("stale not pruned / user handler lost:\n%s", s)
	}
	if n := strings.Count(s, "hookbell hook finished"); n != 1 {
		t.Errorf("finished handlers = %d:\n%s", n, s)
	}
	if n := strings.Count(s, "hookbell hook permission"); n != 1 {
		t.Errorf("permission handlers = %d", n)
	}
	if _, changed, _ := Merge(out, "hookbell"); changed {
		t.Error("not idempotent")
	}
}
