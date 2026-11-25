// Package ratelimit defines the types shared by every limiter in this repo.
//
// The learn/ package has small single-process versions of each algorithm.
// The memory/ and redislimit/ packages are the ones meant for real services,
// and httplimit/ wires any of them into net/http.
package ratelimit

import (
	"context"
	"errors"
	"fmt"
	"time"
)

var (
	ErrInvalidLimit = errors.New("ratelimit: invalid limit")
	ErrInvalidCost  = errors.New("ratelimit: cost must be at least 1")
	ErrCostTooHigh  = errors.New("ratelimit: cost is larger than burst")
)

// CheckCost validates n against a limiter whose largest single spend is capacity.
func CheckCost(n, capacity int) error {
	if n < 1 {
		return ErrInvalidCost
	}
	if n > capacity {
		return ErrCostTooHigh
	}
	return nil
}

// Limit is the traffic contract: Rate requests per Period, with bursts of up to Burst.
// Window based algorithms ignore Burst.
type Limit struct {
	Rate   int
	Period time.Duration
	Burst  int
}

func PerSecond(rate int) Limit { return Limit{Rate: rate, Period: time.Second, Burst: rate} }
func PerMinute(rate int) Limit { return Limit{Rate: rate, Period: time.Minute, Burst: rate} }
func PerHour(rate int) Limit   { return Limit{Rate: rate, Period: time.Hour, Burst: rate} }

// WithBurst returns a copy of l with a different burst size.
func (l Limit) WithBurst(burst int) Limit {
	l.Burst = burst
	return l
}

func (l Limit) Validate() error {
	if l.Rate <= 0 || l.Period <= 0 || l.Burst < 0 {
		return fmt.Errorf("%w: %s", ErrInvalidLimit, l)
	}
	return nil
}

// BurstOrRate returns Burst, falling back to Rate when Burst is not set.
func (l Limit) BurstOrRate() int {
	if l.Burst > 0 {
		return l.Burst
	}
	return l.Rate
}

// Interval is the time it takes to earn back one request.
func (l Limit) Interval() time.Duration {
	return l.Period / time.Duration(l.Rate)
}

func (l Limit) String() string {
	return fmt.Sprintf("%d/%s (burst %d)", l.Rate, l.Period, l.Burst)
}

// Result is what a limiter decided for one call.
type Result struct {
	Allowed   bool
	Limit     Limit
	Remaining int

	// RetryAfter is how long to wait before the same call can succeed. Zero when allowed.
	RetryAfter time.Duration

	// ResetAfter is how long until the key is back to full capacity.
	ResetAfter time.Duration
}

// Limiter is implemented by memory.Store, every redislimit limiter and Fallback.
type Limiter interface {
	// AllowN reports whether n requests for key fit in limit, and consumes them if so.
	AllowN(ctx context.Context, key string, limit Limit, n int) (Result, error)
}

// Allow is AllowN with n = 1.
func Allow(ctx context.Context, l Limiter, key string, limit Limit) (Result, error) {
	return l.AllowN(ctx, key, limit, 1)
}
