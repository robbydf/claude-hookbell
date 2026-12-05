package channel

import (
	"context"
	"errors"
	"testing"
	"time"
)

var errPlain = errors.New("plain")

func TestRetryPolicyDo(t *testing.T) {
	trans := func(after time.Duration) error { return Transient(errors.New("boom"), after) }
	cases := []struct {
		name      string
		retries   int
		errs      []error // result of each attempt; the last repeats
		wantCalls int
		wantErr   bool
		wantWaits []time.Duration
	}{
		{"success first try", 2, []error{nil}, 1, false, nil},
		{"transient then success", 2, []error{trans(0), nil}, 2, false, []time.Duration{time.Second}},
		{"two transient then success", 2, []error{trans(0), trans(0), nil}, 3, false, []time.Duration{time.Second, 3 * time.Second}},
		{"gives up after max attempts", 2, []error{trans(0)}, 3, true, []time.Duration{time.Second, 3 * time.Second}},
		{"retries=0 disables", 0, []error{trans(0)}, 1, true, nil},
		{"non-transient is not retried", 2, []error{errPlain}, 1, true, nil},
		{"retry-after hint wins", 2, []error{trans(2 * time.Second), nil}, 2, false, []time.Duration{2 * time.Second}},
		{"hint capped", 2, []error{trans(time.Hour), nil}, 2, false, []time.Duration{MaxWait}},
		{"5 retries cap each wait", 5, []error{trans(0)}, 6, true,
			[]time.Duration{time.Second, 3 * time.Second, 6 * time.Second, MaxWait, MaxWait}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var waits []time.Duration
			var retried []int
			p := RetryPolicy{
				Retries: tc.retries,
				Sleep:   func(_ context.Context, d time.Duration) error { waits = append(waits, d); return nil },
				Jitter:  func() time.Duration { return 0 },
				OnRetry: func(attempt int, _ time.Duration, _ error) { retried = append(retried, attempt) },
			}
			calls := 0
			n, err := p.Do(context.Background(), func(context.Context) error {
				e := tc.errs[min(calls, len(tc.errs)-1)]
				calls++
				return e
			})
			if calls != tc.wantCalls || n != tc.wantCalls {
				t.Errorf("calls=%d attempts=%d want %d", calls, n, tc.wantCalls)
			}
			if (err != nil) != tc.wantErr {
				t.Errorf("err=%v", err)
			}
			if len(waits) != len(tc.wantWaits) || len(retried) != len(tc.wantWaits) {
				t.Fatalf("waits=%v retried=%v want %v", waits, retried, tc.wantWaits)
			}
			for i := range waits {
				if waits[i] != tc.wantWaits[i] {
					t.Errorf("wait %d = %s want %s", i, waits[i], tc.wantWaits[i])
				}
			}
		})
	}
}

func TestRetryPolicyJitterBounded(t *testing.T) {
	p := RetryPolicy{}
	for range 200 {
		if w := p.Wait(0, 0); w < time.Second || w >= time.Second+MaxJitter {
			t.Fatalf("wait %s out of range", w)
		}
	}
}

func TestRetryStopsWhenContextEnds(t *testing.T) {
	p := RetryPolicy{Retries: 2, Jitter: func() time.Duration { return 0 },
		Sleep: func(context.Context, time.Duration) error { t.Error("must not sleep"); return nil }}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	n, err := p.Do(ctx, func(context.Context) error { return Transient(errPlain, 0) })
	if n != 1 || err == nil {
		t.Errorf("n=%d err=%v", n, err)
	}
	// A wait longer than the time left is not slept.
	ctx, cancel = context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	n, err = p.Do(ctx, func(context.Context) error { return Transient(errPlain, 0) })
	if n != 1 || err == nil {
		t.Errorf("deadline: n=%d err=%v", n, err)
	}
}

func TestRetryAttemptTimeout(t *testing.T) {
	p := RetryPolicy{Retries: 1, Attempt: 20 * time.Millisecond, Jitter: func() time.Duration { return 0 },
		Sleep: func(context.Context, time.Duration) error { return nil }}
	calls := 0
	_, err := p.Do(context.Background(), func(ctx context.Context) error {
		calls++
		<-ctx.Done()
		return Transient(ctx.Err(), 0)
	})
	if calls != 2 || !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("calls=%d err=%v", calls, err)
	}
}

func TestParseRetryAfter(t *testing.T) {
	for in, want := range map[string]time.Duration{"3": 3 * time.Second, " 7 ": 7 * time.Second, "": 0, "0": 0, "-1": 0, "abc": 0,
		"Wed, 21 Oct 2015 07:28:00 GMT": 0, "99999": 0} {
		if got := ParseRetryAfter(in); got != want {
			t.Errorf("%q: %s want %s", in, got, want)
		}
	}
}

func TestTransientStatus(t *testing.T) {
	for code, want := range map[int]bool{200: false, 400: false, 401: false, 403: false, 404: false, 429: true, 500: true, 502: true, 503: true} {
		if TransientStatus(code) != want {
			t.Errorf("%d", code)
		}
	}
}

func TestRetryPolicyWaitCapIncludesJitter(t *testing.T) {
	p := RetryPolicy{Jitter: func() time.Duration { return MaxJitter - 1 }}
	if w := p.Wait(0, time.Hour); w != MaxWait {
		t.Fatalf("wait %v, want cap %v", w, MaxWait)
	}
	p.Jitter = func() time.Duration { return -time.Hour }
	if w := p.Wait(0, 0); w < time.Second {
		t.Fatalf("negative jitter shortened wait to %v", w)
	}
}
