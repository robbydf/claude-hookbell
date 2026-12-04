package cli

import (
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestReadInputTimesOut(t *testing.T) {
	pr, pw := io.Pipe() // never written or closed
	defer func() { _ = pw.Close() }()
	start := time.Now()
	if _, err := readInput(pr); err == nil {
		t.Fatal("want timeout error")
	}
	if time.Since(start) > stdinTimeout+2*time.Second {
		t.Fatal("took too long")
	}
}

func TestCleanSpoolRemovesOnlyStale(t *testing.T) {
	dir := t.TempDir()
	old, fresh := filepath.Join(dir, "old.json"), filepath.Join(dir, "fresh.json")
	for _, p := range []string{old, fresh} {
		if err := os.WriteFile(p, []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	past := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(old, past, past); err != nil {
		t.Fatal(err)
	}
	cleanSpool(dir)
	if _, err := os.Stat(old); err == nil {
		t.Error("stale spool file kept")
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Error("fresh spool file removed")
	}
}
