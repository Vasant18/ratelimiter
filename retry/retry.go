// Package retry is the client half of rate limiting: an http.RoundTripper
// that backs off on 429 and 503 instead of hammering the server.
package retry

import (
	"context"
	"io"
	"math/rand/v2"
	"net/http"
	"strconv"
	"time"
)

// Transport retries 429 and 503 responses. It waits for Retry-After when the
// server sends it, or exponential backoff with full jitter when it doesn't.
// Requests whose body can't be replayed are never retried.
type Transport struct {
	Base       http.RoundTripper
	MaxRetries int           // default 3
	BaseDelay  time.Duration // default 100ms
	MaxDelay   time.Duration // default 10s; a longer Retry-After is returned to the caller

	sleep  func(context.Context, time.Duration) error
	jitter func() float64
}

func (t *Transport) RoundTrip(req *http.Request) (*http.Response, error) {
	base := t.Base
	if base == nil {
		base = http.DefaultTransport
	}
	maxRetries := orDefault(t.MaxRetries, 3)
	replayable := req.Body == nil || req.Body == http.NoBody || req.GetBody != nil

	for attempt := 0; ; attempt++ {
		resp, err := base.RoundTrip(req)
		if err != nil || !retryable(resp.StatusCode) || !replayable || attempt >= maxRetries {
			return resp, err
		}

		delay, ok := t.delay(resp, attempt)
		if !ok {
			return resp, nil
		}
		io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		resp.Body.Close()

		if err := t.wait(req.Context(), delay); err != nil {
			return nil, err
		}
		if req.GetBody != nil {
			body, err := req.GetBody()
			if err != nil {
				return nil, err
			}
			req = req.Clone(req.Context())
			req.Body = body
		}
	}
}

func retryable(status int) bool {
	return status == http.StatusTooManyRequests || status == http.StatusServiceUnavailable
}

// delay returns how long to wait before the next attempt, or false if the
// server asked for longer than MaxDelay.
func (t *Transport) delay(resp *http.Response, attempt int) (time.Duration, bool) {
	baseDelay := orDefault(t.BaseDelay, 100*time.Millisecond)
	maxDelay := orDefault(t.MaxDelay, 10*time.Second)

	if after, ok := parseRetryAfter(resp.Header.Get("Retry-After"), time.Now()); ok {
		if after > maxDelay {
			return 0, false
		}
		// Every client that got the same Retry-After would otherwise come back in the same instant.
		return after + time.Duration(t.rand()*float64(baseDelay)), true
	}

	backoff := min(maxDelay, baseDelay<<min(attempt, 30))
	return time.Duration(t.rand() * float64(backoff)), true
}

// parseRetryAfter accepts both forms from RFC 9110: delay-seconds and an HTTP date.
func parseRetryAfter(v string, now time.Time) (time.Duration, bool) {
	if v == "" {
		return 0, false
	}
	if secs, err := strconv.Atoi(v); err == nil && secs >= 0 {
		return time.Duration(secs) * time.Second, true
	}
	if at, err := http.ParseTime(v); err == nil {
		return max(0, at.Sub(now)), true
	}
	return 0, false
}

func (t *Transport) rand() float64 {
	if t.jitter != nil {
		return t.jitter()
	}
	return rand.Float64()
}

func (t *Transport) wait(ctx context.Context, d time.Duration) error {
	if t.sleep != nil {
		return t.sleep(ctx, d)
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func orDefault[T comparable](v, def T) T {
	var zero T
	if v == zero {
		return def
	}
	return v
}
