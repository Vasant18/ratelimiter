// Package redislimit shares rate limits between every instance of a service
// through Redis.
//
// Each algorithm is one Lua script, so the read, decide and write happen
// atomically on the Redis server. The scripts read the time from Redis
// (TIME) instead of trusting the app servers' clocks, which keeps instances
// with skewed clocks from disagreeing about the same key. Requires Redis 5+.
//
// Keys are wrapped in a {hash tag}, so a key and anything derived from it
// stay on one Redis Cluster slot.
package redislimit

import (
	"context"
	"crypto/rand"
	"embed"
	"encoding/hex"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/Vasant18/ratelimiter"
)

//go:embed scripts/*.lua
var scripts embed.FS

type Algorithm int

const (
	GCRA Algorithm = iota
	TokenBucket
	SlidingWindow
	SlidingLog
	FixedWindow
)

var algorithmNames = map[Algorithm]string{
	GCRA:          "gcra",
	TokenBucket:   "tokenbucket",
	SlidingWindow: "slidingwindow",
	SlidingLog:    "slidinglog",
	FixedWindow:   "fixedwindow",
}

func (a Algorithm) String() string { return algorithmNames[a] }

func ParseAlgorithm(s string) (Algorithm, error) {
	for a, name := range algorithmNames {
		if name == s {
			return a, nil
		}
	}
	return 0, fmt.Errorf("redislimit: unknown algorithm %q", s)
}

// Limiter implements ratelimit.Limiter on top of a Redis client, ring or cluster client.
type Limiter struct {
	rdb    redis.Scripter
	algo   Algorithm
	script *redis.Script
	prefix string
}

// New returns a limiter. Keys are stored as <prefix><algorithm>:{<key>}.
func New(rdb redis.Scripter, algo Algorithm, prefix string) *Limiter {
	src, err := scripts.ReadFile("scripts/" + algo.String() + ".lua")
	if err != nil {
		panic(fmt.Sprintf("redislimit: no script for algorithm %d", algo))
	}
	return &Limiter{rdb: rdb, algo: algo, script: redis.NewScript(string(src)), prefix: prefix}
}

func (l *Limiter) Algorithm() Algorithm { return l.algo }

func (l *Limiter) AllowN(ctx context.Context, key string, limit ratelimit.Limit, n int) (ratelimit.Result, error) {
	if err := limit.Validate(); err != nil {
		return ratelimit.Result{}, err
	}
	if err := ratelimit.CheckCost(n, l.capacity(limit)); err != nil {
		return ratelimit.Result{}, err
	}
	args, err := l.args(limit, n)
	if err != nil {
		return ratelimit.Result{}, err
	}

	k := l.prefix + l.algo.String() + ":{" + key + "}"
	vals, err := l.script.Run(ctx, l.rdb, []string{k}, args...).Int64Slice()
	if err != nil {
		return ratelimit.Result{}, fmt.Errorf("redislimit: %w", err)
	}
	if len(vals) != 4 {
		return ratelimit.Result{}, fmt.Errorf("redislimit: unexpected script reply %v", vals)
	}

	return ratelimit.Result{
		Allowed:    vals[0] == 1,
		Limit:      limit,
		Remaining:  int(max(vals[1], 0)),
		RetryAfter: time.Duration(max(vals[2], 0)) * time.Microsecond,
		ResetAfter: time.Duration(max(vals[3], 0)) * time.Microsecond,
	}, nil
}

// capacity is the most a key can spend at once: the burst for bucket
// algorithms and the rate for window algorithms.
func (l *Limiter) capacity(limit ratelimit.Limit) int {
	switch l.algo {
	case GCRA, TokenBucket:
		return limit.BurstOrRate()
	default:
		return limit.Rate
	}
}

func (l *Limiter) args(limit ratelimit.Limit, n int) ([]any, error) {
	periodUS := limit.Period.Microseconds()
	switch l.algo {
	case GCRA:
		interval := limit.Interval().Microseconds()
		if interval < 1 {
			return nil, fmt.Errorf("%w: %s is finer than 1µs per request", ratelimit.ErrInvalidLimit, limit)
		}
		return []any{interval, limit.BurstOrRate(), n}, nil
	case TokenBucket:
		return []any{limit.Rate, periodUS, limit.BurstOrRate(), n}, nil
	case SlidingLog:
		return []any{limit.Rate, periodUS, n, memberID()}, nil
	default:
		return []any{limit.Rate, periodUS, n}, nil
	}
}

// memberID makes sliding log entries unique when two requests land in the same microsecond.
func memberID() string {
	var b [8]byte
	rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
