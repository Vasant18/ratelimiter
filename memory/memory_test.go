package memory

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Vasant18/ratelimiter"
)

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func newStore(t *testing.T) (*Store, *fakeClock) {
	clk := &fakeClock{t: time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)}
	s := New(WithClock(clk.Now), WithCleanupInterval(0))
	t.Cleanup(s.Close)
	return s, clk
}

func TestBurstThenRefill(t *testing.T) {
	s, clk := newStore(t)
	ctx := context.Background()
	limit := ratelimit.PerSecond(10)

	for i := range 10 {
		r, err := s.AllowN(ctx, "k", limit, 1)
		if err != nil || !r.Allowed {
			t.Fatalf("request %d: allowed=%v err=%v", i, r.Allowed, err)
		}
		if r.Remaining != 9-i {
			t.Fatalf("request %d: remaining=%d, want %d", i, r.Remaining, 9-i)
		}
	}

	r, _ := s.AllowN(ctx, "k", limit, 1)
	if r.Allowed {
		t.Fatal("11th request allowed")
	}
	if r.RetryAfter != 100*time.Millisecond {
		t.Fatalf("RetryAfter = %s, want 100ms", r.RetryAfter)
	}
	if r.ResetAfter != time.Second {
		t.Fatalf("ResetAfter = %s, want 1s", r.ResetAfter)
	}

	clk.Advance(r.RetryAfter)
	if r, _ := s.AllowN(ctx, "k", limit, 1); !r.Allowed {
		t.Fatal("not allowed after waiting RetryAfter")
	}
}

func TestBurstSmallerThanRate(t *testing.T) {
	s, _ := newStore(t)
	limit := ratelimit.PerMinute(60).WithBurst(5)

	allowed := 0
	for range 20 {
		if r, _ := s.AllowN(context.Background(), "k", limit, 1); r.Allowed {
			allowed++
		}
	}
	if allowed != 5 {
		t.Fatalf("allowed %d, want 5", allowed)
	}
}

func TestCost(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	limit := ratelimit.PerSecond(10)

	if r, _ := s.AllowN(ctx, "k", limit, 7); !r.Allowed || r.Remaining != 3 {
		t.Fatalf("cost 7: allowed=%v remaining=%d", r.Allowed, r.Remaining)
	}
	r, _ := s.AllowN(ctx, "k", limit, 4)
	if r.Allowed {
		t.Fatal("cost 4 with 3 remaining was allowed")
	}
	if r.Remaining != 3 {
		t.Fatalf("a rejected call must not consume: remaining=%d", r.Remaining)
	}
	if _, err := s.AllowN(ctx, "k", limit, 11); !errors.Is(err, ratelimit.ErrCostTooHigh) {
		t.Fatalf("cost above burst: err=%v", err)
	}
}

func TestNonPositiveCostIsRejected(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	limit := ratelimit.PerSecond(10)

	s.AllowN(ctx, "k", limit, 10)
	for _, n := range []int{0, -5} {
		if _, err := s.AllowN(ctx, "k", limit, n); !errors.Is(err, ratelimit.ErrInvalidCost) {
			t.Fatalf("cost %d: err=%v", n, err)
		}
	}
	if r, _ := s.AllowN(ctx, "k", limit, 1); r.Allowed {
		t.Fatal("a negative cost must not hand back capacity")
	}
}

func TestInvalidLimit(t *testing.T) {
	s, _ := newStore(t)
	_, err := s.AllowN(context.Background(), "k", ratelimit.Limit{}, 1)
	if !errors.Is(err, ratelimit.ErrInvalidLimit) {
		t.Fatalf("err=%v", err)
	}
}

func TestConcurrentCallersNeverExceedBurst(t *testing.T) {
	s, _ := newStore(t)
	limit := ratelimit.PerMinute(500)

	var allowed atomic.Int64
	var wg sync.WaitGroup
	for range 50 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 100 {
				if r, _ := s.AllowN(context.Background(), "hot", limit, 1); r.Allowed {
					allowed.Add(1)
				}
			}
		}()
	}
	wg.Wait()

	if got := allowed.Load(); got != 500 {
		t.Fatalf("allowed %d, want exactly 500", got)
	}
}

func TestEvictIdle(t *testing.T) {
	s, clk := newStore(t)
	limit := ratelimit.PerSecond(1)

	for i := range 100 {
		s.AllowN(context.Background(), strconv.Itoa(i), limit, 1)
	}
	if s.Len() != 100 {
		t.Fatalf("Len() = %d, want 100", s.Len())
	}

	clk.Advance(500 * time.Millisecond)
	s.evictIdle()
	if s.Len() != 100 {
		t.Fatal("evicted keys that have not recovered yet")
	}

	clk.Advance(500 * time.Millisecond)
	s.evictIdle()
	if s.Len() != 0 {
		t.Fatalf("Len() = %d after recovery, want 0", s.Len())
	}
}

func BenchmarkAllowOneKey(b *testing.B) {
	s := New(WithCleanupInterval(0))
	defer s.Close()
	limit := ratelimit.PerSecond(1_000_000_000)
	ctx := context.Background()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			s.AllowN(ctx, "hot", limit, 1)
		}
	})
}

func BenchmarkAllowManyKeys(b *testing.B) {
	s := New(WithCleanupInterval(0))
	defer s.Close()
	limit := ratelimit.PerSecond(100)
	ctx := context.Background()

	keys := make([]string, 10_000)
	for i := range keys {
		keys[i] = "user:" + strconv.Itoa(i)
	}
	var n atomic.Uint64
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			s.AllowN(ctx, keys[n.Add(1)%uint64(len(keys))], limit, 1)
		}
	})
}
