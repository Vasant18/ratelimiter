package learn

import (
	"sync"
	"time"
)

// GCRA (Generic Cell Rate Algorithm) behaves like TokenBucket but stores a
// single timestamp per key: the theoretical arrival time (TAT) of the next
// request if the client sent at exactly the allowed rate.
//
// A request is allowed if it is not more than burst intervals ahead of
// schedule. One number per key and no float refill math is why redis-cell,
// go-redis/redis_rate and this repo's production limiters use it.
type GCRA struct {
	Now clock

	mu       sync.Mutex
	interval time.Duration
	burst    time.Duration
	tat      map[string]time.Time
}

func NewGCRA(limit int, period time.Duration, burst int) *GCRA {
	interval := period / time.Duration(limit)
	return &GCRA{
		interval: interval,
		burst:    interval * time.Duration(burst),
		tat:      map[string]time.Time{},
	}
}

func (g *GCRA) Allow(key string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()

	now := g.Now.now()
	tat := g.tat[key]
	if tat.Before(now) {
		tat = now
	}

	newTat := tat.Add(g.interval)
	if newTat.Sub(now) > g.burst {
		return false
	}
	g.tat[key] = newTat
	return true
}
