package learn

import (
	"testing"
	"time"
)

func TestBoundaryBurstTokenBucket(t *testing.T) {
	clk := newFakeClock("11:59:59")
	l := NewTokenBucket(100.0/60, 100)
	l.Now = clk.Now
	// The full bucket absorbs the first 100, then 2s of refill buys 3 more.
	boundaryBurst(t, clk, l.Allow, 103)
}

func TestBoundaryBurstGCRA(t *testing.T) {
	clk := newFakeClock("11:59:59")
	l := NewGCRA(100, time.Minute, 100)
	l.Now = clk.Now
	boundaryBurst(t, clk, l.Allow, 103)
}

func TestTokenBucketRefills(t *testing.T) {
	clk := newFakeClock("12:00:00")
	l := NewTokenBucket(2, 4)
	l.Now = clk.Now

	if got := allowN(l.Allow, 10); got != 4 {
		t.Fatalf("burst: allowed %d, want 4", got)
	}
	clk.Advance(time.Second)
	if got := allowN(l.Allow, 10); got != 2 {
		t.Fatalf("after 1s: allowed %d, want 2", got)
	}
	clk.Advance(time.Hour)
	if got := allowN(l.Allow, 10); got != 4 {
		t.Fatalf("bucket should cap at burst: allowed %d, want 4", got)
	}
}

func TestLeakyBucketSpacesRequests(t *testing.T) {
	clk := newFakeClock("12:00:00")
	l := NewLeakyBucket(10, 3)
	l.Now = clk.Now

	want := []time.Duration{0, 100 * time.Millisecond, 200 * time.Millisecond}
	for i, w := range want {
		wait, ok := l.Allow("user")
		if !ok || wait != w {
			t.Fatalf("request %d: got (%s, %v), want (%s, true)", i, wait, ok, w)
		}
	}
	if _, ok := l.Allow("user"); ok {
		t.Fatal("queue is full, request should be rejected")
	}

	clk.Advance(100 * time.Millisecond)
	if wait, ok := l.Allow("user"); !ok || wait != 200*time.Millisecond {
		t.Fatalf("after one drip: got (%s, %v), want (200ms, true)", wait, ok)
	}
}

func TestGCRAMatchesTokenBucket(t *testing.T) {
	clk := newFakeClock("12:00:00")
	g := NewGCRA(2, time.Second, 4)
	g.Now = clk.Now
	tb := NewTokenBucket(2, 4)
	tb.Now = clk.Now

	steps := []time.Duration{0, 100 * time.Millisecond, 700 * time.Millisecond, 2 * time.Second, 50 * time.Millisecond}
	for _, step := range steps {
		clk.Advance(step)
		for i := range 6 {
			if a, b := g.Allow("user"), tb.Allow("user"); a != b {
				t.Fatalf("after %s, request %d: gcra=%v token bucket=%v", step, i, a, b)
			}
		}
	}
}
