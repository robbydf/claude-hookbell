package cli

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/robbydf/claude-hookbell/internal/config"
	"github.com/robbydf/claude-hookbell/internal/logx"
)

func TestSpoolRefusesSymlinkedDir(t *testing.T) {
	base := t.TempDir()
	real := filepath.Join(base, "real")
	if err := os.Mkdir(real, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, filepath.Join(base, "spool")); err != nil {
		t.Skip("symlinks unavailable:", err)
	}
	t.Setenv("HOOKBELL_STATE_DIR", filepath.Join(base, "state"))
	if err := spawnDeliver(spool{}); err == nil {
		t.Fatal("spawnDeliver used a symlinked spool directory")
	}
	if ents, _ := os.ReadDir(real); len(ents) != 0 {
		t.Errorf("files written through the symlink: %v", ents)
	}
}

func TestDeliverFromFileRefusesSymlinkedFileAndDir(t *testing.T) {
	base := t.TempDir()
	t.Setenv("HOOKBELL_STATE_DIR", filepath.Join(base, "state"))
	dir := filepath.Join(base, "spool")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(base, "secret.json")
	if err := os.WriteFile(target, []byte(`{"alert":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "alert-1.json")
	if err := os.Symlink(target, link); err != nil {
		t.Skip("symlinks unavailable:", err)
	}
	log := logx.New(filepath.Join(base, "log"), false)
	deliverFromFile(config.Config{}, log, link)
	if _, err := os.Stat(target); err != nil {
		t.Errorf("symlink target was touched: %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(base, "log")); len(b) == 0 {
		t.Error("refusal not logged")
	}
}

func TestNoSpoolWithoutCacheDir(t *testing.T) {
	t.Setenv("HOOKBELL_STATE_DIR", "")
	t.Setenv("HOME", "")
	t.Setenv("XDG_CACHE_HOME", "")
	if _, err := os.UserCacheDir(); err == nil {
		t.Skip("platform finds a cache dir without HOME")
	}
	if spoolDir() != "" {
		t.Errorf("spoolDir = %q", spoolDir())
	}
	if inSpoolDir(filepath.Join(os.TempDir(), "alert.json")) {
		t.Error("temp dir accepted as spool")
	}
	if err := spawnDeliver(spool{}); err == nil {
		t.Fatal("spawnDeliver succeeded without a spool")
	}
}
