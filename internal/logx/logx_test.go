package logx

import (
	"bufio"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestRedact(t *testing.T) {
	in := "a xoxb-123-abc b xoxp-9-z https://hooks.slack.com/services/T0/B0/XYZ " +
		"https://api.telegram.org/bot123456:AAH-x_y/sendMessage mine=hunter22"
	out := Redact(in, "hunter22")
	for _, bad := range []string{"xoxb-", "xoxp-", "T0/B0", "AAH-x_y", "hunter22"} {
		if strings.Contains(out, bad) {
			t.Errorf("%q still in %q", bad, out)
		}
	}
	if !strings.Contains(out, "api.telegram.org/[REDACTED]/sendMessage") {
		t.Errorf("unexpected: %s", out)
	}
}

func TestLogLines(t *testing.T) {
	p := filepath.Join(t.TempDir(), "d", "x.log")
	l := New(p, false)
	l.Error("boom", "err", errors.New("post https://hooks.slack.com/services/A/B/C failed"), "n", 3)
	l.Debug("hidden")
	l.Info("ok")
	f, _ := os.Open(p)
	defer func() { _ = f.Close() }()
	var lines []map[string]any
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var m map[string]any
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			t.Fatal(err)
		}
		lines = append(lines, m)
	}
	if len(lines) != 2 || lines[0]["level"] != "error" || lines[0]["n"].(float64) != 3 {
		t.Fatalf("%v", lines)
	}
	if strings.Contains(lines[0]["err"].(string), "services/A") {
		t.Error("secret leaked into log")
	}
	New(p, true).Debug("shown")
	if b, _ := os.ReadFile(p); !strings.Contains(string(b), "shown") {
		t.Error("debug not written")
	}
}

func TestNilLogger(t *testing.T) {
	var l *Logger
	l.Error("x")
	l.Debug("x")
}

func TestRotation(t *testing.T) {
	p := filepath.Join(t.TempDir(), "x.log")
	if err := os.WriteFile(p, make([]byte, MaxSize+1), 0o600); err != nil {
		t.Fatal(err)
	}
	New(p, false).Info("fresh")
	if st, err := os.Stat(p + ".1"); err != nil || st.Size() <= MaxSize {
		t.Errorf("backup missing: %v", err)
	}
	if st, _ := os.Stat(p); st.Size() > 1000 {
		t.Errorf("log not reset: %d", st.Size())
	}
}

func TestConcurrentWrites(t *testing.T) {
	p := filepath.Join(t.TempDir(), "x.log")
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); New(p, false).Info("m") }() // separate loggers
	}
	wg.Wait()
	b, _ := os.ReadFile(p)
	if n := strings.Count(string(b), "\n"); n != 20 {
		t.Errorf("lines = %d", n)
	}
}

func TestRedactSlackAppTokenAndTicket(t *testing.T) {
	in := "tok xapp-1-A0TEST-123456-secretvalue dial wss://wss-primary.slack.com/link/?ticket=TICKETSECRET&app_id=A1 " +
		`Get "https://wss.slack.com/link?ticket=ABC123": EOF`
	out := Redact(in)
	for _, bad := range []string{"xapp-", "secretvalue", "TICKETSECRET", "ABC123"} {
		if strings.Contains(out, bad) {
			t.Errorf("%q still in %q", bad, out)
		}
	}
}

func TestLogDoesNotFollowSymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	if err := os.WriteFile(target, []byte("orig"), 0o600); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "x.log")
	if err := os.Symlink(target, p); err != nil {
		t.Skip("symlinks unavailable:", err)
	}
	New(p, false).Error("boom")
	if b, _ := os.ReadFile(target); string(b) != "orig" {
		t.Errorf("symlink target written: %q", b)
	}
}

func TestRotateRefusesSymlinkedBackup(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	if err := os.WriteFile(target, []byte("orig"), 0o600); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "x.log")
	if err := os.Symlink(target, p+".1"); err != nil {
		t.Skip("symlinks unavailable:", err)
	}
	big := make([]byte, MaxSize+1)
	if err := os.WriteFile(p, big, 0o600); err != nil {
		t.Fatal(err)
	}
	New(p, false).Error("boom")
	if fi, err := os.Lstat(p + ".1"); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Error("backup symlink was replaced")
	}
	if b, _ := os.ReadFile(target); string(b) != "orig" {
		t.Errorf("symlink target written: %q", b)
	}
	if fi, _ := os.Stat(p); fi.Size() <= MaxSize {
		t.Error("log was rotated despite the symlinked backup")
	}
}

func TestDefaultPathNeverTemp(t *testing.T) {
	t.Setenv("HOME", "")
	t.Setenv("XDG_CACHE_HOME", "")
	if _, err := os.UserCacheDir(); err == nil {
		t.Skip("platform finds a cache dir without HOME")
	}
	if p := DefaultPath(); p != "" {
		t.Errorf("DefaultPath = %q", p)
	}
	New("", false).Error("discarded") // must not panic or write anywhere
}
