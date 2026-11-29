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

	// Unix nanoseconds until which Primary is skipped; 0 while Primary is healthy.
	downUntil atomic.Int64
	probing   atomic.Bool
}

type FallbackOptions struct {
	// Instances is how many servers share the limit. The local fallback
	// enforces limit/Instances so the fleet stays close to the global limit.
	Instances int

	// Timeout bounds each call to Primary. Zero adds no timeout.
	Timeout time.Duration

	// Cooldown is how long to stay on Secondary after Primary fails, so a dead
	// store does not cost Timeout on every request. After it, a single request
	// probes Primary while the rest stay on Secondary.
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
	healthy := f.downUntil.Load() == 0
	if healthy || f.startProbe() {
		r, err := f.callPrimary(ctx, key, l, n)
		if !healthy {
			f.probing.Store(false)
		}
		if err == nil {
			if !healthy {
				f.downUntil.Store(0)
			}
			return r, nil
		}
		if IsCallerError(err) || ctx.Err() != nil {
			return r, err
		}
		// max keeps a zero cooldown from storing 0, which means healthy.
		f.downUntil.Store(max(1, f.opts.Now().Add(f.opts.Cooldown).UnixNano()))
		if f.opts.OnError != nil {
			f.opts.OnError(err)
		}
	}
	return f.secondary.AllowN(ctx, key, f.localLimit(l), n)
}

// startProbe lets one caller at a time try Primary once the cooldown is over.
func (f *Fallback) startProbe() bool {
	if f.opts.Now().UnixNano() < f.downUntil.Load() {
		return false
	}
	return f.probing.CompareAndSwap(false, true)
}

// Degraded reports whether Primary is considered down, so calls go to
// Secondary apart from recovery probes.
func (f *Fallback) Degraded() bool {
	return f.downUntil.Load() != 0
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
