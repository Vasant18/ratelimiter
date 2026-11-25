package redislimit

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"

	"github.com/Vasant18/ratelimiter"
)

var allAlgorithms = []Algorithm{GCRA, TokenBucket, SlidingWindow, SlidingLog, FixedWindow}

type server struct {
	m   *miniredis.Miniredis
	rdb *redis.Client
	now time.Time
}

func newServer(t *testing.T, hhmmss string) *server {
	t.Helper()
	m := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: m.Addr()})
	t.Cleanup(func() { rdb.Close() })

	now, err := time.Parse(time.DateTime, "2026-01-01 "+hhmmss)
	if err != nil {
		t.Fatal(err)
	}
	s := &server{m: m, rdb: rdb, now: now}
	m.SetTime(now)
	return s
}

func (s *server) advance(d time.Duration) {
	s.now = s.now.Add(d)
	s.m.SetTime(s.now)
	s.m.FastForward(d)
}

func allowN(t *testing.T, l *Limiter, limit ratelimit.Limit, n int) int {
	t.Helper()
	ok := 0
	for range n {
		r, err := l.AllowN(context.Background(), "user", limit, 1)
		if err != nil {
			t.Fatal(err)
		}
		if r.Allowed {
			ok++
		}
	}
	return ok
}

// Same scenario and numbers as the learn package: the shared versions must agree.
func TestBoundaryBurstMatchesLearn(t *testing.T) {
	want := map[Algorithm]int{
		FixedWindow:   200,
		SlidingLog:    100,
		SlidingWindow: 101,
		TokenBucket:   103,
		GCRA:          103,
	}
	for _, algo := range allAlgorithms {
		t.Run(algo.String(), func(t *testing.T) {
			s := newServer(t, "11:59:59")
			l := New(s.rdb, algo, "rl:")
			limit := ratelimit.PerMinute(100)

			got := allowN(t, l, limit, 100)
			s.advance(2 * time.Second)
			got += allowN(t, l, limit, 100)

			if got != want[algo] {
				t.Fatalf("allowed %d of 200, want %d", got, want[algo])
			}
		})
	}
}

func TestRetryAfterIsHonest(t *testing.T) {
	for _, algo := range allAlgorithms {
		t.Run(algo.String(), func(t *testing.T) {
			s := newServer(t, "12:00:10")
			l := New(s.rdb, algo, "rl:")
			limit := ratelimit.PerSecond(10)
			ctx := context.Background()

			for range 10 {
				l.AllowN(ctx, "user", limit, 1)
			}
			r, err := l.AllowN(ctx, "user", limit, 1)
			if err != nil {
				t.Fatal(err)
			}
			if r.Allowed || r.RetryAfter <= 0 {
				t.Fatalf("over the limit: allowed=%v retryAfter=%s", r.Allowed, r.RetryAfter)
			}

			s.advance(r.RetryAfter - time.Millisecond)
			if r, _ := l.AllowN(ctx, "user", limit, 1); r.Allowed {
				t.Fatal("allowed before RetryAfter")
			}
			s.advance(time.Millisecond)
			if r, _ := l.AllowN(ctx, "user", limit, 1); !r.Allowed {
				t.Fatalf("not allowed after RetryAfter (%s)", r.RetryAfter)
			}
		})
	}
}

func TestRemainingCountsDown(t *testing.T) {
	for _, algo := range allAlgorithms {
		t.Run(algo.String(), func(t *testing.T) {
			s := newServer(t, "12:00:00")
			l := New(s.rdb, algo, "rl:")
			limit := ratelimit.PerMinute(5)

			for i := range 5 {
				r, err := l.AllowN(context.Background(), "user", limit, 1)
				if err != nil || !r.Allowed || r.Remaining != 4-i {
					t.Fatalf("request %d: allowed=%v remaining=%d err=%v", i, r.Allowed, r.Remaining, err)
				}
			}
		})
	}
}

func TestCostAndRejectedCallsDoNotConsume(t *testing.T) {
	for _, algo := range allAlgorithms {
		t.Run(algo.String(), func(t *testing.T) {
			s := newServer(t, "12:00:00")
			l := New(s.rdb, algo, "rl:")
			limit := ratelimit.PerMinute(10)
			ctx := context.Background()

			if r, _ := l.AllowN(ctx, "user", limit, 7); !r.Allowed {
				t.Fatal("cost 7 of 10 rejected")
			}
			if r, _ := l.AllowN(ctx, "user", limit, 4); r.Allowed {
				t.Fatal("cost 4 with 3 left was allowed")
			}
			if r, _ := l.AllowN(ctx, "user", limit, 3); !r.Allowed {
				t.Fatal("the rejected call consumed capacity")
			}
		})
	}
}

func TestBadCosts(t *testing.T) {
	s := newServer(t, "12:00:00")
	for _, algo := range allAlgorithms {
		l := New(s.rdb, algo, "rl:")
		if _, err := l.AllowN(context.Background(), "u", ratelimit.PerMinute(10), 11); !errors.Is(err, ratelimit.ErrCostTooHigh) {
			t.Errorf("%s: cost above capacity: err=%v", algo, err)
		}
		if _, err := l.AllowN(context.Background(), "u", ratelimit.PerMinute(10), -1); !errors.Is(err, ratelimit.ErrInvalidCost) {
			t.Errorf("%s: negative cost: err=%v", algo, err)
		}
	}
}

func TestKeysExpire(t *testing.T) {
	for _, algo := range allAlgorithms {
		t.Run(algo.String(), func(t *testing.T) {
			s := newServer(t, "12:00:00")
			l := New(s.rdb, algo, "rl:")
			l.AllowN(context.Background(), "user", ratelimit.PerMinute(10), 1)

			key := "rl:" + algo.String() + ":{user}"
			if ttl := s.m.TTL(key); ttl <= 0 || ttl > 2*time.Minute {
				t.Fatalf("TTL(%s) = %s", key, ttl)
			}
			s.advance(3 * time.Minute)
			if s.m.Exists(key) {
				t.Fatal("key outlived its window")
			}
		})
	}
}

func TestAlgorithmsDoNotShareState(t *testing.T) {
	s := newServer(t, "12:00:00")
	limit := ratelimit.PerMinute(1)
	ctx := context.Background()
	for _, algo := range allAlgorithms {
		if r, _ := New(s.rdb, algo, "rl:").AllowN(ctx, "user", limit, 1); !r.Allowed {
			t.Fatalf("%s saw another algorithm's state", algo)
		}
	}
}

func TestRedisDown(t *testing.T) {
	s := newServer(t, "12:00:00")
	s.m.Close()
	_, err := New(s.rdb, GCRA, "rl:").AllowN(context.Background(), "user", ratelimit.PerMinute(10), 1)
	if err == nil {
		t.Fatal("want an error when Redis is unreachable")
	}
}

func TestParseAlgorithm(t *testing.T) {
	for _, algo := range allAlgorithms {
		got, err := ParseAlgorithm(algo.String())
		if err != nil || got != algo {
			t.Fatalf("ParseAlgorithm(%q) = %v, %v", algo, got, err)
		}
	}
	if _, err := ParseAlgorithm("nope"); err == nil {
		t.Fatal("want an error for an unknown algorithm")
	}
}
