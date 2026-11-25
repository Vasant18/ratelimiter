package learn

import (
	"testing"
	"time"
)

type fakeClock struct{ t time.Time }

func newFakeClock(hhmmss string) *fakeClock {
	t, err := time.Parse(time.DateTime, "2026-01-01 "+hhmmss)
	if err != nil {
		panic(err)
	}
	return &fakeClock{t: t}
}

func (c *fakeClock) Now() time.Time          { return c.t }
func (c *fakeClock) Advance(d time.Duration) { c.t = c.t.Add(d) }

func allowN(allow func(string) bool, n int) int {
	ok := 0
	for range n {
		if allow("user") {
			ok++
		}
	}
	return ok
}

// boundaryBurst sends 100 requests at 11:59:59 and 100 more at 12:00:01.
func boundaryBurst(t *testing.T, clk *fakeClock, allow func(string) bool, want int) {
	t.Helper()
	got := allowN(allow, 100)
	clk.Advance(2 * time.Second)
	got += allowN(allow, 100)
	if got != want {
		t.Fatalf("allowed %d of 200, want %d", got, want)
	}
}

func TestBoundaryBurstFixedWindow(t *testing.T) {
	clk := newFakeClock("11:59:59")
	l := NewFixedWindow(100, time.Minute)
	l.Now = clk.Now
	boundaryBurst(t, clk, l.Allow, 200)
}

func TestBoundaryBurstSlidingLog(t *testing.T) {
	clk := newFakeClock("11:59:59")
	l := NewSlidingLog(100, time.Minute)
	l.Now = clk.Now
	boundaryBurst(t, clk, l.Allow, 100)
}

func TestBoundaryBurstSlidingWindow(t *testing.T) {
	clk := newFakeClock("11:59:59")
	l := NewSlidingWindow(100, time.Minute)
	l.Now = clk.Now
	// 59/60 of the previous 100 still count, so there is room for one more.
	boundaryBurst(t, clk, l.Allow, 101)
}

func TestFixedWindowResets(t *testing.T) {
	clk := newFakeClock("12:00:00")
	l := NewFixedWindow(3, time.Minute)
	l.Now = clk.Now

	if got := allowN(l.Allow, 5); got != 3 {
		t.Fatalf("allowed %d, want 3", got)
	}
	clk.Advance(59 * time.Second)
	if l.Allow("user") {
		t.Fatal("allowed before the window ended")
	}
	clk.Advance(time.Second)
	if !l.Allow("user") {
		t.Fatal("not allowed in the next window")
	}
}

func TestSlidingLogForgetsOldRequests(t *testing.T) {
	clk := newFakeClock("12:00:00")
	l := NewSlidingLog(2, time.Minute)
	l.Now = clk.Now

	l.Allow("user")
	clk.Advance(30 * time.Second)
	l.Allow("user")
	if l.Allow("user") {
		t.Fatal("third request inside the window was allowed")
	}

	clk.Advance(30 * time.Second)
	if !l.Allow("user") {
		t.Fatal("first request should have left the window")
	}
	if l.Allow("user") {
		t.Fatal("second request is still inside the window")
	}
}

func TestSlidingWindowWeightsPreviousWindow(t *testing.T) {
	clk := newFakeClock("12:00:00")
	l := NewSlidingWindow(10, time.Minute)
	l.Now = clk.Now

	allowN(l.Allow, 10)

	// 15s into the next window, 75% of the previous 10 still count.
	clk.Advance(75 * time.Second)
	if got := allowN(l.Allow, 10); got != 2 {
		t.Fatalf("allowed %d, want 2", got)
	}
}

func TestSlidingWindowDropsStaleWindows(t *testing.T) {
	clk := newFakeClock("12:00:00")
	l := NewSlidingWindow(10, time.Minute)
	l.Now = clk.Now

	allowN(l.Allow, 10)
	clk.Advance(3 * time.Minute)
	if got := allowN(l.Allow, 20); got != 10 {
		t.Fatalf("allowed %d, want 10", got)
	}
}

func TestKeysAreIndependent(t *testing.T) {
	l := NewFixedWindow(1, time.Minute)
	if !l.Allow("alice") || !l.Allow("bob") {
		t.Fatal("each key should get its own limit")
	}
	if l.Allow("alice") {
		t.Fatal("alice is over her limit")
	}
}
