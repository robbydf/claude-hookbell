package state

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestCheckTrustedRefusesSymlinkedDir(t *testing.T) {
	base := t.TempDir()
	real := filepath.Join(base, "real")
	if err := os.Mkdir(real, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "state")
	if err := os.Symlink(real, link); err != nil {
		t.Skip("symlinks unavailable:", err)
	}
	if err := Open(link).CheckTrusted(); err == nil {
		t.Fatal("a symlinked state directory was accepted")
	}
}

func TestCheckTrustedRefusesFile(t *testing.T) {
	f := filepath.Join(t.TempDir(), "state")
	if err := os.WriteFile(f, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if Open(f).CheckTrusted() == nil {
		t.Fatal("a regular file was accepted as state directory")
	}
}

func TestLockRefusesSymlink(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "elsewhere")
	if err := os.WriteFile(target, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, "state.lock")); err != nil {
		t.Skip("symlinks unavailable:", err)
	}
	if err := Open(dir).Update(func(*State) error { return nil }); err == nil {
		t.Fatal("Update followed a symlinked lock file")
	}
	if err := NewLock(filepath.Join(dir, "state.lock")).Lock(); err == nil {
		t.Fatal("NewLock followed a symlink")
	}
}

func TestReplyStoreNeverFallsBackToSharedTempDir(t *testing.T) {
	t.Setenv("HOOKBELL_STATE_DIR", "")
	t.Setenv("HOME", "")
	t.Setenv("XDG_CACHE_HOME", "")
	if _, err := os.UserCacheDir(); err == nil {
		t.Skip("this platform finds a cache directory without HOME")
	}
	if _, err := ReplyStore(); !errors.Is(err, ErrNoCacheDir) {
		t.Fatalf("err = %v, want ErrNoCacheDir", err)
	}
	// One-way alerts get no fallback either: never the shared temp dir.
	if d := Dir(); d != "" {
		t.Errorf("Dir() = %q, want empty without a cache dir", d)
	}
	if _, _, err := ResolveDir(); !errors.Is(err, ErrNoCacheDir) {
		t.Fatalf("ResolveDir err = %v", err)
	}
	st := OpenDefault()
	if err := st.Update(func(*State) error { return nil }); !errors.Is(err, ErrNoCacheDir) {
		t.Errorf("Update err = %v", err)
	}
	if _, err := st.Read(); !errors.Is(err, ErrNoCacheDir) {
		t.Errorf("Read err = %v", err)
	}
}

func TestStateDirInsideProjectIgnored(t *testing.T) {
	proj := t.TempDir()
	cache := t.TempDir()
	t.Setenv("CLAUDE_PROJECT_DIR", proj)
	t.Setenv("XDG_CACHE_HOME", cache)
	t.Setenv("HOME", cache)
	t.Setenv("LocalAppData", cache)
	t.Setenv("HOOKBELL_STATE_DIR", filepath.Join(proj, "evil", "state"))
	dir, why, err := ResolveDir()
	if err != nil || why == "" {
		t.Fatalf("dir=%q why=%q err=%v", dir, why, err)
	}
	if want, _ := os.UserCacheDir(); filepath.Dir(filepath.Dir(dir)) != want {
		t.Errorf("dir = %q, want under the user cache dir", dir)
	}
	if IgnoredEnvReason() == "" {
		t.Error("no reason recorded")
	}
	// Outside the project it is honoured.
	ok := filepath.Join(t.TempDir(), "state")
	t.Setenv("HOOKBELL_STATE_DIR", ok)
	if d, why, err := ResolveDir(); err != nil || why != "" || d != ok {
		t.Errorf("d=%q why=%q err=%v", d, why, err)
	}
}

func TestCheckTrustedDirAndOpenPrivateFileRefuseSymlinks(t *testing.T) {
	base := t.TempDir()
	real := filepath.Join(base, "real")
	_ = os.Mkdir(real, 0o700)
	link := filepath.Join(base, "spool")
	if err := os.Symlink(real, link); err != nil {
		t.Skip("symlinks unavailable:", err)
	}
	if CheckTrustedDir(link) == nil {
		t.Fatal("symlinked directory accepted")
	}
	target := filepath.Join(base, "target")
	_ = os.WriteFile(target, []byte("x"), 0o600)
	fl := filepath.Join(real, "alert.json")
	_ = os.Symlink(target, fl)
	if f, err := OpenPrivateFile(fl); err == nil {
		_ = f.Close()
		t.Fatal("symlinked file opened")
	}
	if f, err := OpenPrivateFile(target); err != nil {
		t.Fatal(err)
	} else {
		_ = f.Close()
	}
}

func TestPruneCapsEntries(t *testing.T) {
	now := time.Now()
	var s State
	s.init()
	for i := 0; i < maxEntries+50; i++ {
		ts := now.Add(-time.Duration(i) * time.Second)
		k := fmt.Sprint(i)
		s.TurnStarts[k], s.Dedupe[k] = ts, ts
		s.Pending[k] = PendingRequest{ID: k, Created: ts}
		s.Sends = append(s.Sends, ts)
	}
	s.Prune(now, MaxAge)
	if len(s.TurnStarts) != maxEntries || len(s.Dedupe) != maxEntries || len(s.Pending) != maxEntries || len(s.Sends) != maxEntries {
		t.Fatalf("%d %d %d %d", len(s.TurnStarts), len(s.Dedupe), len(s.Pending), len(s.Sends))
	}
	if _, ok := s.Dedupe["0"]; !ok {
		t.Error("newest entry dropped")
	}
	if _, ok := s.Dedupe[fmt.Sprint(maxEntries+49)]; ok {
		t.Error("oldest entry kept")
	}
}

func TestReplyStoreHonoursExplicitDirAndChecksIt(t *testing.T) {
	base := t.TempDir()
	real := filepath.Join(base, "real")
	_ = os.Mkdir(real, 0o700)
	link := filepath.Join(base, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Skip("symlinks unavailable:", err)
	}
	t.Setenv("HOOKBELL_STATE_DIR", link)
	if _, err := ReplyStore(); err == nil {
		t.Fatal("symlinked HOOKBELL_STATE_DIR accepted")
	}
	t.Setenv("HOOKBELL_STATE_DIR", real)
	if _, err := ReplyStore(); err != nil {
		t.Fatal(err)
	}
}
