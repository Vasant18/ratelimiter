package learn

import (
	"math"
	"sync"
	"time"
)

// TokenBucket refills tokens at a steady rate up to burst. Each request takes one.
//
// A full bucket lets a client burst up to burst requests at once, then they get
// rate per second on average. Refill is computed lazily from the time since the
// last call, so there is no background goroutine.
type TokenBucket struct {
	Now clock

	mu    sync.Mutex
	rate  float64
	burst float64
	keys  map[string]*bucket
}

type bucket struct {
	tokens float64
	last   time.Time
}

func NewTokenBucket(ratePerSecond float64, burst int) *TokenBucket {
	return &TokenBucket{rate: ratePerSecond, burst: float64(burst), keys: map[string]*bucket{}}
}

func (t *TokenBucket) Allow(key string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()

	now := t.Now.now()
	b, ok := t.keys[key]
	if !ok {
		b = &bucket{tokens: t.burst, last: now}
		t.keys[key] = b
	}

	elapsed := now.Sub(b.last).Seconds()
	b.tokens = math.Min(t.burst, b.tokens+elapsed*t.rate)
	b.last = now

	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}
