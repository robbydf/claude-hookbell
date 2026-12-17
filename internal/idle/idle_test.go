package idle

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestParseIoreg(t *testing.T) {
	out := `+-o IOHIDSystem  <class IOHIDSystem>
    {
      "HIDIdleTime" = 4294967296
      "Other" = 5
    }`
	d, err := parseIoreg(out)
	if err != nil || d != 4294967296*time.Nanosecond {
		t.Fatalf("got %v %v", d, err)
	}
	for _, bad := range []string{"", "nothing", `"HIDIdleTime" = abc`, `"HIDIdleTime" = 99999999999999999999999`} {
		if _, err := parseIoreg(bad); err == nil {
			t.Errorf("%q: want error", bad)
		}
	}
}

func TestParseMillis(t *testing.T) {
	tests := []struct {
		in   string
		want time.Duration
		err  bool
	}{
		{"1500\n", 1500 * time.Millisecond, false},
		{"  42\r\n", 42 * time.Millisecond, false},
		{"\ufeff7\r\n", 7 * time.Millisecond, false},
		{"warning\n900\r\n", 900 * time.Millisecond, false},
		{"0", 0, false},
		{"", 0, true},
		{"abc", 0, true},
		{"-5", 0, true},
		{"1.5", 0, true},
	}
	for _, tc := range tests {
		got, err := parseMillis(tc.in)
		if (err != nil) != tc.err || got != tc.want {
			t.Errorf("%q: got %v, %v", tc.in, got, err)
		}
	}
}

func TestIsWSL(t *testing.T) {
	tests := []struct {
		ver     string
		interop bool
		env     string
		want    bool
	}{
		{"Linux version 5.15.90.1-microsoft-standard-WSL2", false, "", true},
		{"Linux version 4.4.0-19041-Microsoft", false, "", true},
		{"Linux version 6.1.0 (debian)", true, "", true},
		{"Linux version 6.1.0 (debian)", false, "Ubuntu", true},
		{"Linux version 6.1.0 (debian)", false, "", false},
		{"", false, "", false},
	}
	for _, tc := range tests {
		if got := isWSL(tc.ver, tc.interop, tc.env); got != tc.want {
			t.Errorf("%+v: got %v", tc, got)
		}
	}
}

func TestTickDiffWraparound(t *testing.T) {
	if got := tickDiff(100, 50); got != 50*time.Millisecond {
		t.Errorf("got %v", got)
	}
	// now wrapped past zero: last = max-9, now = 10 -> 20ms
	if got := tickDiff(10, 0xFFFFFFFF-9); got != 20*time.Millisecond {
		t.Errorf("got %v", got)
	}
}

func TestFixedAndUnavailable(t *testing.T) {
	d, err := Fixed(time.Minute, nil).Idle(context.Background())
	if d != time.Minute || err != nil {
		t.Fatal(d, err)
	}
	if _, err := (unavailable{}).Idle(context.Background()); !errors.Is(err, ErrUnavailable) {
		t.Fatal(err)
	}
	if Detect().Method() == "" {
		t.Fatal("empty method")
	}
}

func TestParseIoregLocked(t *testing.T) {
	locked := `+-o Root  <class IORegistryEntry>
    {
      "IOConsoleLocked" = Yes
      "IOConsoleUsers" = ({"kCGSSessionOnConsoleKey"=Yes,"CGSSessionScreenIsLocked"=Yes})
    }`
	unlocked := `+-o Root  <class IORegistryEntry>
    {
      "IOConsoleUsers" = ({"kCGSSessionOnConsoleKey"=Yes,"CGSSessionScreenIsLocked"=No})
    }`
	noKey := `+-o Root  <class IORegistryEntry>
    { "IOKitBuildVersion" = "x" }`
	for name, tc := range map[string]struct {
		in   string
		want bool
	}{"locked": {locked, true}, "explicit no": {unlocked, false}, "key absent": {noKey, false}} {
		got, err := parseIoregLocked(tc.in)
		if err != nil || got != tc.want {
			t.Errorf("%s: got %v, %v", name, got, err)
		}
	}
	if _, err := parseIoregLocked("  \n"); err == nil {
		t.Error("empty output must be an error")
	}
}

func TestParseLockedHintAndBool(t *testing.T) {
	for in, want := range map[string]bool{"yes\n": true, "no\n": false, " YES ": true} {
		if got, err := parseLockedHint(in); err != nil || got != want {
			t.Errorf("hint %q: %v, %v", in, got, err)
		}
	}
	if _, err := parseLockedHint("maybe"); err == nil {
		t.Error("bad hint accepted")
	}
	for in, want := range map[string]bool{"True\r\n": true, "\ufeffFalse": false, "noise\nTrue\n": true} {
		if got, err := parseBool(in); err != nil || got != want {
			t.Errorf("bool %q: %v, %v", in, got, err)
		}
	}
	if _, err := parseBool("x"); err == nil {
		t.Error("bad bool accepted")
	}
}

func TestLockedHelper(t *testing.T) {
	ctx := context.Background()
	if _, err := Locked(ctx, Fixed(0, nil)); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("detector without lock support: %v", err)
	}
	if got, err := Locked(ctx, FixedLock(Fixed(0, nil), true, nil)); err != nil || !got {
		t.Fatalf("got %v, %v", got, err)
	}
}
