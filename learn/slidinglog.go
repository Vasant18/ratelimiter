package learn

import (
	"sync"
	"time"
)

// SlidingLog keeps the timestamp of every allowed request and counts the ones
// inside the last window.
//
// Exact: never more than limit requests in any rolling window. The cost is
// memory, one timestamp per request, so a 10k/hour limit stores 10k entries per key.
type SlidingLog struct {
	Now clock

	mu     sync.Mutex
	limit  int
	window time.Duration
	logs   map[string][]time.Time
}

func NewSlidingLog(limit int, window time.Duration) *SlidingLog {
	return &SlidingLog{limit: limit, window: window, logs: map[string][]time.Time{}}
}

func (s *SlidingLog) Allow(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	now := s.Now.now()
	cutoff := now.Add(-s.window)

	log := s.logs[key]
	i := 0
	for i < len(log) && !log[i].After(cutoff) {
		i++
	}
	log = log[i:]

	if len(log) >= s.limit {
		s.logs[key] = log
		return false
	}
	s.logs[key] = append(log, now)
	return true
}
