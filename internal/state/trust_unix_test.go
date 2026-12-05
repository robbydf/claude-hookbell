//go:build unix

package state

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestCheckTrustedCreatesPrivateDir(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "a", "state")
	if err := Open(dir).CheckTrusted(); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(dir)
	if err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("dir: %v %v", fi, err)
	}
}

func TestCheckTrustedFixesLooseMode(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o775); err != nil {
		t.Fatal(err)
	}
	if err := Open(dir).CheckTrusted(); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(dir); fi.Mode().Perm() != 0o700 {
		t.Errorf("mode = %v, want 0700", fi.Mode().Perm())
	}
}

func TestCheckTrustedRefusesSymlinkedDir(t *testing.T) {
	base := t.TempDir()
	real := filepath.Join(base, "real")
	if err := os.Mkdir(real, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "state")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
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

func TestCheckTrustedRefusesDirOwnedByAnotherUser(t *testing.T) {
	if os.Getuid() != 0 {
		t.Skip("needs root to hand a directory to another user")
	}
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(dir, 12345, -1); err != nil {
		t.Skip("cannot chown:", err)
	}
	if Open(dir).CheckTrusted() == nil {
		t.Fatal("a directory owned by another user was accepted")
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
		t.Fatal(err)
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
	_ = os.Symlink(real, link)
	t.Setenv("HOOKBELL_STATE_DIR", link)
	if _, err := ReplyStore(); err == nil {
		t.Fatal("symlinked HOOKBELL_STATE_DIR accepted")
	}
	t.Setenv("HOOKBELL_STATE_DIR", real)
	if _, err := ReplyStore(); err != nil {
		t.Fatal(err)
	}
}
