# Ratelimiter

Rate limiting in Go, written twice: once plainly, to see how each algorithm
behaves, and once to run in production, shared across servers through Redis and
still standing when Redis is not.

## Which algorithm, and what it actually enforces

A client sends 100 requests at 11:59:59 and 100 more at 12:00:01, against a
limit of 100 a minute. How many get through?

| Algorithm | State per key | Allowed | What it promises | Pick it when |
|---|---|---|---|---|
| Fixed window | 1 counter | **200** | at most N per calendar window | edge bursts are fine and cheap matters |
| Sliding log | a timestamp per request | **100** | exactly N in any rolling window | it's a hard rule: logins, OTPs |
| Sliding window counter | 2 counters | **101** | close to rolling, assuming even traffic | general API limits |
| Token bucket | tokens + a time | **103** | bursts up to `burst`, `rate` on average | short bursts, capped average |
| GCRA | 1 time | **103** | the token bucket's decisions, half the state | the same, cheaper |
| Leaky bucket (queue) | 1 time | n/a | spaces a burst out instead of refusing it | what's behind you can't take spikes |

Tests in both `learn/` and `redislimit/` assert these numbers, so the production
versions are checked against the plain ones.

## Use it

```go
limiter := ratelimit.NewFallback(redislimit.New(rdb, redislimit.GCRA, "rl:"), memory.New(),
    ratelimit.FallbackOptions{Instances: 3, Timeout: 50 * time.Millisecond, Cooldown: 5 * time.Second})

limit := httplimit.New(httplimit.Options{
    Limiter: limiter,
    Name:    "api",
    Key:     httplimit.FirstOf(httplimit.Header("X-API-Key", validKey), httplimit.ForwardedFor(1)),
    Limit:   func(r *http.Request) ratelimit.Limit { return tiers[tierOf(r)] },
})
mux.Handle("GET /api/hello", limit(hello))
```

Allowed responses carry `RateLimit-Limit`, `-Remaining` and `-Reset`; a 429
carries `Retry-After`, and `retry.Transport` on the client side honours it with
jitter.

![Instances sharing Redis, and falling back to local limits](docs/diagrams/ratelimiter-architecture.svg)

## What the production version gets right

- **The key**: IPv6 grouped by /64, `X-Forwarded-For` read from the right, an API
  key's own budget only once it's validated.
- **One step in Redis**: each algorithm is a Lua script, with time from Redis's
  `TIME`, so skewed servers agree and no two servers both allow the 100th request.
- **Redis down**: a 50 ms budget per call, then local limits of `limit / instances`
  for a 5 s cooldown, with one request probing Redis while the rest stay local.
  No fallback means fail closed (503), unless you opt in to fail open.

## Measured

Three servers behind nginx sharing one Redis, 64 workers, free tier (10/s, burst
10): GCRA served 12,558 requests a second at p50 4.4 ms, and every one of 50 keys
got exactly 109 requests against a ceiling of 111. With Redis stopped for five
seconds mid-run there were no errors, at the cost of a fresh burst per key on
each switch. The in-process store answers in 57 ns with no allocations.
Details in [docs/production.md](docs/production.md).

## Run it

```sh
make test                 # Redis tests against miniredis
make up                   # 3 servers + nginx + Redis on :8080
curl -i -H 'X-API-Key: free-1' localhost:8080/api/hello
make loadtest             # fails if any key got more than its limit
```

## Not done

Tested on a single Redis node only (the scripts are cluster-safe by construction:
one key each, in hash tags). No multi-region budgets.

## Reading

[Stripe on rate limiters](https://stripe.com/blog/rate-limiters) ·
[Cloudflare on counting at scale](https://blog.cloudflare.com/counting-things-a-lot-of-different-things/) ·
[Brandur Leach on GCRA](https://brandur.org/rate-limiting) ·
[RateLimit header fields, IETF draft](https://datatracker.ietf.org/doc/draft-ietf-httpapi-ratelimit-headers/)

[`learn/`](learn), one algorithm per file · [Production detail](docs/production.md) · [Diagrams](docs/diagrams) · MIT
