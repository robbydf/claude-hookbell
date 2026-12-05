package state

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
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
	// One-way alerts keep the old fallback.
	if d := Dir(); d == "" {
		t.Error("Dir() empty")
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
