package learn

import (
	"sync"
	"time"
)

// FixedWindow counts requests per calendar window (12:00:00-12:00:59, 12:01:00-...).
//
// Cheapest of all: one counter per key. The catch is the window edge: a client
// can send limit requests at 12:00:59 and limit more at 12:01:00.
type FixedWindow struct {
	Now clock

	mu     sync.Mutex
	limit  int
	window time.Duration
	keys   map[string]*fixedState
}

type fixedState struct {
	start time.Time
	count int
}

func NewFixedWindow(limit int, window time.Duration) *FixedWindow {
	return &FixedWindow{limit: limit, window: window, keys: map[string]*fixedState{}}
}

func (f *FixedWindow) Allow(key string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()

	start := f.Now.now().Truncate(f.window)
	s, ok := f.keys[key]
	if !ok || !s.start.Equal(start) {
		s = &fixedState{start: start}
		f.keys[key] = s
	}

	if s.count >= f.limit {
		return false
	}
	s.count++
	return true
}
