package channel

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"math/rand/v2"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// TransientError marks a delivery failure that is worth retrying: a network
// error, a timeout, HTTP 5xx or HTTP 429. RetryAfter is the server's
// rate-limit hint (0 = none). It wraps the original error, so its text and
// errors.As behaviour are unchanged for callers that do not retry.
type TransientError struct {
	Err        error
	RetryAfter time.Duration
}

func (e *TransientError) Error() string { return e.Err.Error() }
func (e *TransientError) Unwrap() error { return e.Err }

// Transient wraps err as retryable with an optional server hint.
func Transient(err error, retryAfter time.Duration) error {
	if err == nil {
		return nil
	}
	return &TransientError{Err: err, RetryAfter: retryAfter}
}

// IsTransient reports whether err is retryable and returns the server hint.
func IsTransient(err error) (time.Duration, bool) {
	var te *TransientError
	if errors.As(err, &te) {
		return te.RetryAfter, true
	}
	return 0, false
}

// TransientStatus reports whether an HTTP status is retryable (5xx, 429).
func TransientStatus(code int) bool { return code == http.StatusTooManyRequests || code >= 500 }

// ClassifyRequestError marks a transport error from http.Client.Do as
// transient, except for cancellation of ctx and for TLS certificate failures,
// which are configuration problems that a retry cannot fix. Timeouts (client
// timeout or ctx deadline) are transient.
func ClassifyRequestError(ctx context.Context, err error) error {
	if err == nil || errors.Is(ctx.Err(), context.Canceled) || errors.Is(err, context.Canceled) {
		return err
	}
	var (
		cv  *tls.CertificateVerificationError
		ua  x509.UnknownAuthorityError
		inv x509.CertificateInvalidError
		hn  x509.HostnameError
	)
	if errors.As(err, &cv) || errors.As(err, &ua) || errors.As(err, &inv) || errors.As(err, &hn) {
		return err
	}
	return Transient(err, 0)
}

// ParseRetryAfter parses a Retry-After header holding delta-seconds (the form
// Slack uses). It returns 0 for anything else.
func ParseRetryAfter(v string) time.Duration {
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil || n <= 0 || n > 3600 {
		return 0
	}
	return time.Duration(n) * time.Second
}

// Retry limits.
const (
	// MaxWait caps every single wait between attempts, including a server hint.
	MaxWait = 10 * time.Second
	// MaxJitter is the upper bound of the random extra wait.
	MaxJitter = 250 * time.Millisecond
)

var defaultBackoff = []time.Duration{1 * time.Second, 3 * time.Second, 6 * time.Second, MaxWait, MaxWait}

// RetryPolicy bounds the retries of one delivery. The zero value makes a single
// attempt. Retrying a send whose request timed out can duplicate the alert if
// the server had already received it; this is accepted (there is no
// idempotency key on either API) in exchange for surviving network blips.
type RetryPolicy struct {
	Retries int // extra attempts after the first
	// Attempt bounds each single attempt (0 = only the parent context).
	Attempt time.Duration
	// Sleep waits d or until ctx ends; nil uses a real timer. Tests inject it.
	Sleep func(ctx context.Context, d time.Duration) error
	// Jitter returns the extra wait added to each backoff; nil uses a random
	// value up to MaxJitter. Tests inject it.
	Jitter func() time.Duration
	// OnRetry is called before each wait; attempt is the number of the failed
	// attempt (1-based).
	OnRetry func(attempt int, wait time.Duration, err error)
}

// Wait returns how long to wait before retry number i (0-based): the server's
// hint if there is one, else the backoff step, plus jitter, capped at MaxWait.
func (p RetryPolicy) Wait(i int, hint time.Duration) time.Duration {
	w := hint
	if w <= 0 {
		w = defaultBackoff[min(i, len(defaultBackoff)-1)]
	}
	var j time.Duration
	if p.Jitter != nil {
		j = max(p.Jitter(), 0)
	} else {
		j = time.Duration(rand.Int64N(int64(MaxJitter)))
	}
	// The cap applies to the final wait, jitter included.
	return min(w+j, MaxWait)
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Do runs fn, retrying while it fails with a transient error, at most
// p.Retries more times. It returns fn's last error and the number of attempts
// made. It stops early when ctx ends, or when the wait would outlast ctx's
// deadline (sleeping then could only waste the remaining time).
func (p RetryPolicy) Do(ctx context.Context, fn func(ctx context.Context) error) (attempts int, err error) {
	sleep := p.Sleep
	if sleep == nil {
		sleep = sleepCtx
	}
	for i := 0; ; i++ {
		actx, cancel := ctx, context.CancelFunc(func() {})
		if p.Attempt > 0 {
			actx, cancel = context.WithTimeout(ctx, p.Attempt)
		}
		err = fn(actx)
		cancel()
		attempts = i + 1
		if err == nil || i >= p.Retries || ctx.Err() != nil {
			return attempts, err
		}
		hint, ok := IsTransient(err)
		if !ok {
			return attempts, err
		}
		wait := p.Wait(i, hint)
		if dl, has := ctx.Deadline(); has && time.Until(dl) <= wait {
			return attempts, err
		}
		if p.OnRetry != nil {
			p.OnRetry(attempts, wait, err)
		}
		if sleep(ctx, wait) != nil {
			return attempts, err
		}
	}
}

// TransientIfRequest returns formatted, marked transient when raw (an error
// from http.Client.Do) is a retryable transport failure, else formatted as is.
// Classification looks at raw, whose type chain formatted may have lost.
func TransientIfRequest(ctx context.Context, raw, formatted error) error {
	if _, ok := IsTransient(ClassifyRequestError(ctx, raw)); ok {
		return Transient(formatted, 0)
	}
	return formatted
}
