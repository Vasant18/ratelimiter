// Package learn has the simplest correct version of each rate limiting algorithm.
//
// Everything here lives in one process behind one mutex, keeps state in plain
// maps and never forgets a key. That makes the algorithms easy to read and
// test, and wrong for a real service. See memory/ and redislimit/ for that.
//
// Every limiter takes its time from the Now field so tests can drive the clock.
package learn

import "time"

type clock func() time.Time

func (c clock) now() time.Time {
	if c == nil {
		return time.Now()
	}
	return c()
}
