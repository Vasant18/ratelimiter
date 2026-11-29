// Package httplimit is net/http middleware around any ratelimit.Limiter.
//
// Allowed responses carry RateLimit-Limit, RateLimit-Remaining and
// RateLimit-Reset. Rejected ones get 429 with Retry-After, so well behaved
// clients know exactly how long to back off.
package httplimit

import (
	"errors"
	"expvar"
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/Vasant18/ratelimiter"
)

var stats = expvar.NewMap("ratelimit")

type Options struct {
	Limiter ratelimit.Limiter

	// Name namespaces keys, so two rules on the same client don't share state.
	Name string

	Key KeyFunc

	// Limit returns the limit for a request, which is where tiers live.
	Limit func(r *http.Request) ratelimit.Limit

	// Cost returns how much a request spends. Defaults to 1.
	Cost func(r *http.Request) int

	// FailOpen lets requests through when the limiter errors. The default,
	// fail closed, answers 503 instead.
	FailOpen bool

	OnError func(r *http.Request, err error)

	// OnAllowed and OnLimited see each decision, e.g. to export metrics.
	// When nil, the decision is counted in the expvar map "ratelimit".
	OnAllowed func(r *http.Request, res ratelimit.Result)
	OnLimited func(r *http.Request, res ratelimit.Result)
}

func New(o Options) func(http.Handler) http.Handler {
	if o.Limiter == nil || o.Key == nil || o.Limit == nil {
		panic("httplimit: Limiter, Key and Limit are required")
	}
	if o.Name == "" {
		o.Name = "default"
	}
	if o.OnAllowed == nil {
		o.OnAllowed = countAs(o.Name + ".allowed")
	}
	if o.OnLimited == nil {
		o.OnLimited = countAs(o.Name + ".limited")
	}

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			key, err := o.Key(r)
			if err != nil {
				stats.Add(o.Name+".no_key", 1)
				http.Error(w, "missing client identity", http.StatusBadRequest)
				return
			}

			cost := 1
			if o.Cost != nil {
				cost = o.Cost(r)
			}

			limit := o.Limit(r)
			res, err := o.Limiter.AllowN(r.Context(), o.Name+":"+key, limit, cost)
			if err != nil {
				o.fail(w, r, next, limit, err)
				return
			}

			setHeaders(w.Header(), res)
			if !res.Allowed {
				o.OnLimited(r, res)
				w.Header().Set("Retry-After", strconv.Itoa(max(1, ceilSeconds(res.RetryAfter))))
				http.Error(w, "rate limit exceeded", http.StatusTooManyRequests)
				return
			}
			o.OnAllowed(r, res)
			next.ServeHTTP(w, r)
		})
	}
}

// fail only fails open for store errors. Bad limits or costs are bugs, and
// letting them through would turn a typo into an unlimited endpoint.
func (o Options) fail(w http.ResponseWriter, r *http.Request, next http.Handler, limit ratelimit.Limit, err error) {
	switch {
	case r.Context().Err() != nil:
		return
	case errors.Is(err, ratelimit.ErrCostTooHigh):
		o.OnLimited(r, ratelimit.Result{Limit: limit})
		http.Error(w, "request is larger than the rate limit allows", http.StatusRequestEntityTooLarge)
		return
	case ratelimit.IsCallerError(err):
		stats.Add(o.Name+".errors", 1)
		if o.OnError != nil {
			o.OnError(r, err)
		}
		http.Error(w, "rate limit misconfigured", http.StatusInternalServerError)
		return
	}

	stats.Add(o.Name+".errors", 1)
	if o.OnError != nil {
		o.OnError(r, err)
	}
	if o.FailOpen {
		next.ServeHTTP(w, r)
		return
	}
	w.Header().Set("Retry-After", "1")
	http.Error(w, "rate limiter unavailable", http.StatusServiceUnavailable)
}

func countAs(name string) func(*http.Request, ratelimit.Result) {
	return func(*http.Request, ratelimit.Result) { stats.Add(name, 1) }
}

func setHeaders(h http.Header, res ratelimit.Result) {
	h.Set("RateLimit-Limit", strconv.Itoa(res.Limit.Rate))
	h.Set("RateLimit-Remaining", strconv.Itoa(res.Remaining))
	h.Set("RateLimit-Reset", strconv.Itoa(ceilSeconds(res.ResetAfter)))
}

func ceilSeconds(d time.Duration) int {
	return int(math.Ceil(d.Seconds()))
}
