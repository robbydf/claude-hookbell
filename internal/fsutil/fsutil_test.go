package fsutil

import (
	"errors"
	"os"
	"syscall"
	"testing"
	"time"
)

func TestRetryTransientThenSuccess(t *testing.T) {
	calls := 0
	var slept []time.Duration
	err := retry(func() error {
		calls++
		if calls < 4 {
			return &os.LinkError{Op: "rename", Err: errSharingViolation}
		}
		return nil
	}, 10, func(d time.Duration) { slept = append(slept, d) })
	if err != nil || calls != 4 {
		t.Fatalf("err=%v calls=%d", err, calls)
	}
	if len(slept) != 3 || slept[0] != 10*time.Millisecond || slept[1] != 20*time.Millisecond || slept[2] != 40*time.Millisecond {
		t.Fatalf("backoff = %v", slept)
	}
}

func TestRetryGivesUpAndBounds(t *testing.T) {
	calls := 0
	var total time.Duration
	err := retry(func() error { calls++; return errAccessDenied }, 8, func(d time.Duration) { total += d })
	if !errors.Is(err, errAccessDenied) || calls != 8 {
		t.Fatalf("err=%v calls=%d", err, calls)
	}
	if total >= 500*time.Millisecond {
		t.Fatalf("total backoff %v too long", total)
	}
}

func TestRetryNonRetryableFailsFast(t *testing.T) {
	calls := 0
	want := &os.LinkError{Op: "rename", Err: syscall.ENOENT}
	err := retry(func() error { calls++; return want }, 10, func(time.Duration) { t.Fatal("slept") })
	if err != want || calls != 1 {
		t.Fatalf("err=%v calls=%d", err, calls)
	}
}

func TestRenameWorks(t *testing.T) {
	d := t.TempDir()
	a, b := d+"/a", d+"/b"
	if err := os.WriteFile(a, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Rename(a, b); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(b); err != nil {
		t.Fatal(err)
	}
	if err := RenameLong(b, a); err != nil {
		t.Fatal(err)
	}
}
