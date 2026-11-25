// Package memory is an in-process GCRA limiter for a single instance, or as
// the local fallback when the shared store is down.
//
// State is one int64 per key, split across shards so goroutines working on
// different keys rarely contend. Keys that have fully recovered carry no
// information, so a janitor drops them.
package memory

import (
	"context"
	"hash/maphash"
	"sync"
	"time"

	"github.com/Vasant18/ratelimiter"
)

const shardCount = 64

type Store struct {
	now     func() time.Time
	cleanup time.Duration
	seed    maphash.Seed
	shards  [shardCount]shard

	done      chan struct{}
	closeOnce sync.Once
}

type shard struct {
	mu sync.Mutex
	// Theoretical arrival time of the next request, in unix nanoseconds.
	tat map[string]int64
}

type Option func(*Store)

func WithClock(now func() time.Time) Option {
	return func(s *Store) { s.now = now }
}

// WithCleanupInterval sets how often idle keys are evicted. Zero disables the janitor.
func WithCleanupInterval(d time.Duration) Option {
	return func(s *Store) { s.cleanup = d }
}

func New(opts ...Option) *Store {
	s := &Store{
		now:     time.Now,
		cleanup: time.Minute,
		seed:    maphash.MakeSeed(),
		done:    make(chan struct{}),
	}
	for _, o := range opts {
		o(s)
	}
	for i := range s.shards {
		s.shards[i].tat = make(map[string]int64)
	}
	if s.cleanup > 0 {
		go s.janitor()
	}
	return s
}

// AllowN keys are not namespaced by limit. Use a different key per rule.
func (s *Store) AllowN(ctx context.Context, key string, l ratelimit.Limit, n int) (ratelimit.Result, error) {
	if err := l.Validate(); err != nil {
		return ratelimit.Result{}, err
	}
	if err := ratelimit.CheckCost(n, l.BurstOrRate()); err != nil {
		return ratelimit.Result{}, err
	}
	burst := int64(l.BurstOrRate())
	if err := ctx.Err(); err != nil {
		return ratelimit.Result{}, err
	}

	interval := l.Interval().Nanoseconds()
	now := s.now().UnixNano()
	sh := &s.shards[maphash.String(s.seed, key)%shardCount]

	sh.mu.Lock()
	tat, ok := sh.tat[key]
	if !ok || tat < now {
		tat = now
	}
	newTat := tat + interval*int64(n)
	allowAt := newTat - burst*interval

	if allowAt > now {
		sh.mu.Unlock()
		return ratelimit.Result{
			Allowed:    false,
			Limit:      l,
			Remaining:  remaining(now, tat, burst, interval),
			RetryAfter: time.Duration(allowAt - now),
			ResetAfter: time.Duration(tat - now),
		}, nil
	}
	sh.tat[key] = newTat
	sh.mu.Unlock()

	return ratelimit.Result{
		Allowed:    true,
		Limit:      l,
		Remaining:  remaining(now, newTat, burst, interval),
		ResetAfter: time.Duration(newTat - now),
	}, nil
}

func remaining(now, tat, burst, interval int64) int {
	r := (now - (tat - burst*interval)) / interval
	if r < 0 {
		return 0
	}
	return int(r)
}

// Len returns the number of keys currently tracked.
func (s *Store) Len() int {
	n := 0
	for i := range s.shards {
		sh := &s.shards[i]
		sh.mu.Lock()
		n += len(sh.tat)
		sh.mu.Unlock()
	}
	return n
}

// Close stops the janitor.
func (s *Store) Close() {
	s.closeOnce.Do(func() { close(s.done) })
}

func (s *Store) janitor() {
	t := time.NewTicker(s.cleanup)
	defer t.Stop()
	for {
		select {
		case <-t.C:
			s.evictIdle()
		case <-s.done:
			return
		}
	}
}

func (s *Store) evictIdle() {
	now := s.now().UnixNano()
	for i := range s.shards {
		sh := &s.shards[i]
		sh.mu.Lock()
		for k, tat := range sh.tat {
			if tat <= now {
				delete(sh.tat, k)
			}
		}
		sh.mu.Unlock()
	}
}
