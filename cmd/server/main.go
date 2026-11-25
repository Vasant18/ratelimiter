// Command server is a demo API with two tiers of API keys, rate limited
// through Redis and falling back to local limits when Redis is down.
package main

import (
	"context"
	"encoding/json"
	"expvar"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/Vasant18/ratelimiter"
	"github.com/Vasant18/ratelimiter/httplimit"
	"github.com/Vasant18/ratelimiter/memory"
	"github.com/Vasant18/ratelimiter/redislimit"
)

var tiers = map[string]ratelimit.Limit{
	"anon": ratelimit.PerSecond(2),
	"free": ratelimit.PerSecond(10),
	"pro":  ratelimit.PerSecond(100).WithBurst(200),
}

func main() {
	var (
		addr        = flag.String("addr", ":8080", "listen address")
		adminAddr   = flag.String("admin-addr", "127.0.0.1:9090", "metrics listen address; keep it off the public interface")
		redisAddr   = flag.String("redis", "", "Redis address; empty uses a local in-memory limiter")
		algoName    = flag.String("algo", "gcra", "gcra, tokenbucket, slidingwindow, slidinglog or fixedwindow")
		instances   = flag.Int("instances", 1, "servers sharing the limit, used to size the local fallback")
		trustedHops = flag.Int("trusted-hops", 0, "proxies in front of this server that append X-Forwarded-For")
		failOpen    = flag.Bool("fail-open", false, "serve requests when no limiter is reachable")
		users       = flag.Int("users", 1000, "number of free-N and pro-N demo API keys")
		name        = flag.String("name", hostname(), "server name sent in X-Served-By")
	)
	flag.Parse()

	log := slog.New(slog.NewTextHandler(os.Stdout, nil))

	algo, err := redislimit.ParseAlgorithm(*algoName)
	if err != nil {
		log.Error("bad -algo", "err", err)
		os.Exit(2)
	}

	local := memory.New()
	defer local.Close()

	var limiter ratelimit.Limiter = local
	if *redisAddr != "" {
		rdb := redis.NewClient(&redis.Options{
			Addr:         *redisAddr,
			DialTimeout:  200 * time.Millisecond,
			ReadTimeout:  50 * time.Millisecond,
			WriteTimeout: 50 * time.Millisecond,
			PoolSize:     64,
		})
		defer rdb.Close()

		fb := ratelimit.NewFallback(redislimit.New(rdb, algo, "rl:"), local, ratelimit.FallbackOptions{
			Instances: *instances,
			Timeout:   50 * time.Millisecond,
			Cooldown:  5 * time.Second,
			OnError:   func(err error) { log.Warn("redis limiter failed, using local limits", "err", err) },
		})
		expvar.Publish("ratelimit_degraded", expvar.Func(func() any { return fb.Degraded() }))
		limiter = fb
	}

	ipKey := httplimit.RemoteIP
	if *trustedHops > 0 {
		ipKey = httplimit.ForwardedFor(*trustedHops)
	}

	keys := demoKeys(*users)
	limit := httplimit.New(httplimit.Options{
		Limiter:  limiter,
		Name:     "api",
		Key:      httplimit.FirstOf(httplimit.Header("X-API-Key", keys.valid), ipKey),
		Limit:    func(r *http.Request) ratelimit.Limit { return tiers[keys.tier(r)] },
		FailOpen: *failOpen,
		OnError:  func(r *http.Request, err error) { log.Error("rate limiter error", "err", err) },
	})

	mux := http.NewServeMux()
	mux.Handle("GET /api/hello", limit(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{"message": "hello", "tier": keys.tier(r)})
	})))
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ok")) })

	admin := http.NewServeMux()
	admin.Handle("GET /debug/vars", expvar.Handler())
	go func() {
		adminSrv := &http.Server{Addr: *adminAddr, Handler: admin, ReadHeaderTimeout: 5 * time.Second}
		if err := adminSrv.ListenAndServe(); err != nil {
			log.Error("admin listener stopped", "err", err)
		}
	}()

	srv := &http.Server{
		Addr:              *addr,
		Handler:           servedBy(*name, mux),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		srv.Shutdown(shutdown)
	}()

	log.Info("listening", "addr", *addr, "name", *name, "redis", *redisAddr, "algo", algo, "instances", *instances)
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Error("server stopped", "err", err)
		os.Exit(1)
	}
}

// apiKeys maps an API key to its tier. A real service would look keys up in
// its database or a cache in front of it.
type apiKeys map[string]string

// demoKeys registers free-0..free-(n-1) and pro-0..pro-(n-1).
func demoKeys(n int) apiKeys {
	keys := make(apiKeys, 2*n)
	for i := range n {
		keys[fmt.Sprintf("free-%d", i)] = "free"
		keys[fmt.Sprintf("pro-%d", i)] = "pro"
	}
	return keys
}

func (k apiKeys) valid(key string) bool { return k[key] != "" }

// tier must agree with the key func: an unknown key is limited as anonymous.
func (k apiKeys) tier(r *http.Request) string {
	if t := k[r.Header.Get("X-API-Key")]; t != "" {
		return t
	}
	return "anon"
}

func servedBy(name string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Served-By", name)
		next.ServeHTTP(w, r)
	})
}

func hostname() string {
	h, _ := os.Hostname()
	return h
}
