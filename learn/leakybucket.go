package learn

import (
	"sync"
	"time"
)

// LeakyBucket is the queue version: requests drip out at a fixed rate, and the
// bucket holds at most capacity waiting requests.
//
// Where TokenBucket lets a burst through at once, LeakyBucket spreads it out.
// Allow does not reject a burst, it tells each request how long to wait so the
// output is perfectly smooth. Good in front of something that hates spikes,
// such as an SMS gateway or a third-party API with its own strict limit.
type LeakyBucket struct {
	Now clock

	mu       sync.Mutex
	interval time.Duration
	capacity int
	next     map[string]time.Time
}

func NewLeakyBucket(ratePerSecond float64, capacity int) *LeakyBucket {
	return &LeakyBucket{
		interval: time.Duration(float64(time.Second) / ratePerSecond),
		capacity: capacity,
		next:     map[string]time.Time{},
	}
}

// Allow returns how long the caller should wait before doing the work, or false
// when the queue is full.
func (l *LeakyBucket) Allow(key string) (time.Duration, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()

	now := l.Now.now()
	next := l.next[key]
	if next.Before(now) {
		next = now
	}

	wait := next.Sub(now)
	if int(wait/l.interval) >= l.capacity {
		return 0, false
	}
	l.next[key] = next.Add(l.interval)
	return wait, true
}
