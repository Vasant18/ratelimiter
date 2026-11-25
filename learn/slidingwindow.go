package learn

import (
	"sync"
	"time"
)

// SlidingWindow is the counter approximation of SlidingLog. It keeps two
// fixed-window counters and weights the previous one by how much of it still
// overlaps the rolling window:
//
//	estimate = previous * (1 - elapsed/window) + current
//
// Two integers per key instead of a log, and close enough for most APIs.
// It assumes requests in the previous window were spread evenly.
type SlidingWindow struct {
	Now clock

	mu     sync.Mutex
	limit  int
	window time.Duration
	keys   map[string]*slidingState
}

type slidingState struct {
	start    time.Time
	previous int
	current  int
}

func NewSlidingWindow(limit int, window time.Duration) *SlidingWindow {
	return &SlidingWindow{limit: limit, window: window, keys: map[string]*slidingState{}}
}

func (s *SlidingWindow) Allow(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	now := s.Now.now()
	start := now.Truncate(s.window)

	st, ok := s.keys[key]
	if !ok {
		st = &slidingState{start: start}
		s.keys[key] = st
	}
	switch {
	case start.Equal(st.start):
	case start.Sub(st.start) == s.window:
		st.previous, st.current, st.start = st.current, 0, start
	default:
		st.previous, st.current, st.start = 0, 0, start
	}

	elapsed := now.Sub(start)
	weight := 1 - float64(elapsed)/float64(s.window)
	estimate := float64(st.previous)*weight + float64(st.current)

	if estimate+1 > float64(s.limit) {
		return false
	}
	st.current++
	return true
}
