package ratelimit

import (
	"context"
	"errors"
	"sync/atomic"
	"time"
)

// Fallback sends calls to a shared Primary (Redis) and degrades to a local
// Secondary (memory.Store) when Primary fails or is too slow, so an outage of
// the limiter's store does not become an outage of the API.
type Fallback struct {
	primary   Limiter
	secondary Limiter
	opts      FallbackOptions

	downUntil atomic.Int64
}

type FallbackOptions struct {
	// Instances is how many servers share the limit. The local fallback
	// enforces limit/Instances so the fleet stays close to the global limit.
	Instances int

	// Timeout bounds each call to Primary. Zero adds no timeout.
	Timeout time.Duration

	// Cooldown is how long to stay on Secondary after Primary fails, so a dead
	// store does not cost Timeout on every request.
	Cooldown time.Duration

	// OnError is called with every Primary failure that triggered the fallback.
	OnError func(error)

	Now func() time.Time
}

func NewFallback(primary, secondary Limiter, opts FallbackOptions) *Fallback {
	if opts.Instances < 1 {
		opts.Instances = 1
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	return &Fallback{primary: primary, secondary: secondary, opts: opts}
}

func (f *Fallback) AllowN(ctx context.Context, key string, l Limit, n int) (Result, error) {
	if !f.Degraded() {
		r, err := f.callPrimary(ctx, key, l, n)
		if err == nil || IsCallerError(err) || ctx.Err() != nil {
			return r, err
		}
		f.downUntil.Store(f.opts.Now().Add(f.opts.Cooldown).UnixNano())
		if f.opts.OnError != nil {
			f.opts.OnError(err)
		}
	}
	return f.secondary.AllowN(ctx, key, f.localLimit(l), n)
}

// Degraded reports whether calls are currently going to Secondary.
func (f *Fallback) Degraded() bool {
	return f.opts.Now().UnixNano() < f.downUntil.Load()
}

func (f *Fallback) callPrimary(ctx context.Context, key string, l Limit, n int) (Result, error) {
	if f.opts.Timeout <= 0 {
		return f.primary.AllowN(ctx, key, l, n)
	}
	ctx, cancel := context.WithTimeout(ctx, f.opts.Timeout)
	defer cancel()
	return f.primary.AllowN(ctx, key, l, n)
}

func (f *Fallback) localLimit(l Limit) Limit {
	if f.opts.Instances == 1 {
		return l
	}
	l.Burst = max(1, l.BurstOrRate()/f.opts.Instances)
	l.Rate = max(1, l.Rate/f.opts.Instances)
	return l
}

// IsCallerError is true for errors caused by the arguments, which would fail
// the same way on any store.
func IsCallerError(err error) bool {
	return errors.Is(err, ErrInvalidLimit) || errors.Is(err, ErrInvalidCost) || errors.Is(err, ErrCostTooHigh)
}
