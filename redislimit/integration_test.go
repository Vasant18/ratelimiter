package redislimit

import (
	"context"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/Vasant18/ratelimiter"
)

// Run with: REDIS_ADDR=localhost:6379 go test ./redislimit -run Integration
func realRedis(t *testing.T) string {
	addr := os.Getenv("REDIS_ADDR")
	if addr == "" {
		t.Skip("REDIS_ADDR not set")
	}
	return addr
}

// Three app servers, each with its own connection pool, share one limit.
func TestIntegrationThreeServersShareOneLimit(t *testing.T) {
	addr := realRedis(t)
	// Slow enough that refill during the test cannot add a request.
	limit := ratelimit.PerHour(300)

	for _, algo := range allAlgorithms {
		t.Run(algo.String(), func(t *testing.T) {
			key := "it-" + strconv.FormatInt(time.Now().UnixNano(), 36)
			prefix := "rl-test:"

			var allowed atomic.Int64
			var wg sync.WaitGroup
			for server := range 3 {
				rdb := redis.NewClient(&redis.Options{Addr: addr, PoolSize: 20})
				defer rdb.Close()
				l := New(rdb, algo, prefix)

				for worker := range 20 {
					wg.Add(1)
					go func() {
						defer wg.Done()
						for range 25 {
							r, err := l.AllowN(context.Background(), key, limit, 1)
							if err != nil {
								t.Errorf("server %d worker %d: %v", server, worker, err)
								return
							}
							if r.Allowed {
								allowed.Add(1)
							}
						}
					}()
				}
			}
			wg.Wait()

			if got := allowed.Load(); got != 300 {
				t.Fatalf("1500 requests from 3 servers: allowed %d, want exactly 300", got)
			}
		})
	}
}

func TestIntegrationRetryAfter(t *testing.T) {
	addr := realRedis(t)
	rdb := redis.NewClient(&redis.Options{Addr: addr})
	defer rdb.Close()

	for _, algo := range allAlgorithms {
		t.Run(algo.String(), func(t *testing.T) {
			l := New(rdb, algo, "rl-test:")
			key := "retry-" + strconv.FormatInt(time.Now().UnixNano(), 36)
			limit := ratelimit.PerSecond(5)
			ctx := context.Background()

			for range 5 {
				l.AllowN(ctx, key, limit, 1)
			}
			r, err := l.AllowN(ctx, key, limit, 1)
			if err != nil || r.Allowed {
				t.Fatalf("6th request: allowed=%v err=%v", r.Allowed, err)
			}
			if r.RetryAfter <= 0 || r.RetryAfter > time.Second {
				t.Fatalf("RetryAfter = %s", r.RetryAfter)
			}
			time.Sleep(r.RetryAfter + 5*time.Millisecond)
			if r, _ := l.AllowN(ctx, key, limit, 1); !r.Allowed {
				t.Fatal("not allowed after sleeping RetryAfter")
			}
		})
	}
}
