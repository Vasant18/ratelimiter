package ratelimit_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/Vasant18/ratelimiter"
	"github.com/Vasant18/ratelimiter/memory"
)

type stubLimiter struct {
	mu    sync.Mutex
	err   error
	delay time.Duration
	calls int

	// When set, each call signals entered and then waits for release.
	entered chan struct{}
	release chan struct{}
}

func (s *stubLimiter) AllowN(ctx context.Context, _ string, l ratelimit.Limit, _ int) (ratelimit.Result, error) {
	s.mu.Lock()
	s.calls++
	err, delay, entered, release := s.err, s.delay, s.entered, s.release
	s.mu.Unlock()

	if release != nil {
		select {
		case entered <- struct{}{}:
		default:
		}
		select {
		case <-release:
		case <-ctx.Done():
			return ratelimit.Result{}, ctx.Err()
		}
	}
	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return ratelimit.Result{}, ctx.Err()
		}
	}
	if err != nil {
		return ratelimit.Result{}, err
	}
	return ratelimit.Result{Allowed: true, Limit: l}, nil
}

func (s *stubLimiter) Calls() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls
}

type clock struct{ t time.Time }

func (c *clock) Now() time.Time { return c.t }

func newFallback(t *testing.T, primary ratelimit.Limiter, opts ratelimit.FallbackOptions) (*ratelimit.Fallback, *clock) {
	clk := &clock{t: time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)}
	local := memory.New(memory.WithClock(clk.Now), memory.WithCleanupInterval(0))
	t.Cleanup(local.Close)
	opts.Now = clk.Now
	return ratelimit.NewFallback(primary, local, opts), clk
}

func TestFallbackUsesPrimaryWhenHealthy(t *testing.T) {
	primary := &stubLimiter{}
	f, _ := newFallback(t, primary, ratelimit.FallbackOptions{})

	for range 5 {
		if r, err := f.AllowN(context.Background(), "k", ratelimit.PerMinute(1), 1); err != nil || !r.Allowed {
			t.Fatalf("allowed=%v err=%v", r.Allowed, err)
		}
	}
	if primary.Calls() != 5 {
		t.Fatalf("primary calls = %d, want 5", primary.Calls())
	}
}

func TestFallbackSplitsLimitAcrossInstances(t *testing.T) {
	primary := &stubLimiter{err: errors.New("connection refused")}
	var seen []error
	f, _ := newFallback(t, primary, ratelimit.FallbackOptions{
		Instances: 4,
		Cooldown:  time.Second,
		OnError:   func(err error) { seen = append(seen, err) },
	})

	allowed := 0
	for range 100 {
		r, err := f.AllowN(context.Background(), "k", ratelimit.PerMinute(100), 1)
		if err != nil {
			t.Fatal(err)
		}
		if r.Allowed {
			allowed++
		}
	}
	if allowed != 25 {
		t.Fatalf("allowed %d locally, want 100/4 = 25", allowed)
	}
	if !f.Degraded() {
		t.Fatal("want Degraded() after a primary failure")
	}
	if len(seen) != 1 || primary.Calls() != 1 {
		t.Fatalf("during the cooldown the primary should not be retried: errors=%d calls=%d", len(seen), primary.Calls())
	}
}

func TestFallbackRecoversAfterCooldown(t *testing.T) {
	primary := &stubLimiter{err: errors.New("connection refused")}
	f, clk := newFallback(t, primary, ratelimit.FallbackOptions{Cooldown: 5 * time.Second})

	f.AllowN(context.Background(), "k", ratelimit.PerMinute(10), 1)
	primary.mu.Lock()
	primary.err = nil
	primary.mu.Unlock()

	clk.t = clk.t.Add(4 * time.Second)
	f.AllowN(context.Background(), "k", ratelimit.PerMinute(10), 1)
	if primary.Calls() != 1 {
		t.Fatal("primary was retried inside the cooldown")
	}

	clk.t = clk.t.Add(time.Second)
	f.AllowN(context.Background(), "k", ratelimit.PerMinute(10), 1)
	if primary.Calls() != 2 || f.Degraded() {
		t.Fatalf("primary should be back: calls=%d degraded=%v", primary.Calls(), f.Degraded())
	}
}

func TestFallbackProbesPrimaryOnceAfterCooldown(t *testing.T) {
	primary := &stubLimiter{err: errors.New("connection refused")}
	f, clk := newFallback(t, primary, ratelimit.FallbackOptions{Cooldown: 5 * time.Second})
	ctx := context.Background()
	limit := ratelimit.PerMinute(100)

	f.AllowN(ctx, "k", limit, 1)
	clk.t = clk.t.Add(5 * time.Second)

	primary.mu.Lock()
	primary.err = nil
	primary.entered = make(chan struct{}, 1)
	primary.release = make(chan struct{})
	primary.mu.Unlock()

	probe := make(chan error)
	go func() {
		_, err := f.AllowN(ctx, "k", limit, 1)
		probe <- err
	}()
	<-primary.entered

	for range 20 {
		callCtx, cancel := context.WithTimeout(ctx, time.Second)
		r, err := f.AllowN(callCtx, "k", limit, 1)
		cancel()
		if err != nil || !r.Allowed {
			t.Fatalf("while the probe is out: allowed=%v err=%v", r.Allowed, err)
		}
	}
	if primary.Calls() != 2 {
		t.Fatalf("primary calls = %d, want 2: only the probe may reach the primary", primary.Calls())
	}

	close(primary.release)
	if err := <-probe; err != nil {
		t.Fatal(err)
	}
	if f.Degraded() {
		t.Fatal("a successful probe should end the fallback")
	}
	f.AllowN(ctx, "k", limit, 1)
	if primary.Calls() != 3 {
		t.Fatalf("primary calls = %d, want 3 after recovery", primary.Calls())
	}
}

func TestFallbackFailedProbeRestartsCooldown(t *testing.T) {
	primary := &stubLimiter{err: errors.New("connection refused")}
	f, clk := newFallback(t, primary, ratelimit.FallbackOptions{Cooldown: 5 * time.Second})
	ctx := context.Background()
	limit := ratelimit.PerMinute(100)

	f.AllowN(ctx, "k", limit, 1)
	clk.t = clk.t.Add(5 * time.Second)
	f.AllowN(ctx, "k", limit, 1)
	if primary.Calls() != 2 || !f.Degraded() {
		t.Fatalf("probe should fail and keep the fallback: calls=%d degraded=%v", primary.Calls(), f.Degraded())
	}

	clk.t = clk.t.Add(4 * time.Second)
	f.AllowN(ctx, "k", limit, 1)
	if primary.Calls() != 2 {
		t.Fatal("primary was retried inside the new cooldown")
	}
}

func TestFallbackTimesOutSlowPrimary(t *testing.T) {
	primary := &stubLimiter{delay: time.Second}
	f, _ := newFallback(t, primary, ratelimit.FallbackOptions{Timeout: 20 * time.Millisecond, Cooldown: time.Second})

	start := time.Now()
	r, err := f.AllowN(context.Background(), "k", ratelimit.PerMinute(10), 1)
	if err != nil || !r.Allowed {
		t.Fatalf("allowed=%v err=%v", r.Allowed, err)
	}
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("waited %s for a slow primary", elapsed)
	}
}

func TestFallbackPassesCallerErrorsThrough(t *testing.T) {
	primary := &stubLimiter{err: ratelimit.ErrCostTooHigh}
	f, _ := newFallback(t, primary, ratelimit.FallbackOptions{Cooldown: time.Second})

	_, err := f.AllowN(context.Background(), "k", ratelimit.PerMinute(10), 1)
	if !errors.Is(err, ratelimit.ErrCostTooHigh) {
		t.Fatalf("err=%v", err)
	}
	if f.Degraded() {
		t.Fatal("a bad request must not trip the fallback")
	}
}
