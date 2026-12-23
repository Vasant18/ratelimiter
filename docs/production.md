# Ratelimiter in production

The detail behind the [README](../README.md): where the middleware sits, choosing the key, atomicity, time, a cluster, Redis failing, talking to clients, observability, and the load test.

## Design

**Where it sits.** In front of the handler, before any real work: there's no
point parsing a body or opening a transaction for a request you're about to
reject. Coarse per-IP limits belong at the edge (CDN or gateway). This
middleware is for the fine-grained ones: per API key, per tier, per endpoint.

**Choosing the key.** Most bypasses happen here, not in the algorithm.

- IPv6 clients are grouped by /64. An ISP hands a customer a whole /64, so
  keying by the full address would let one laptop rotate through 2^64 budgets.
- `X-Forwarded-For` is read from the right, skipping only proxies you run.
  The leftmost entry is whatever the client typed.
- An API key only gets its own budget after it's validated. Otherwise every
  made-up key is a fresh budget. Unknown keys fall back to the IP limit.
- Keys are typed (`ip:…`, `h:X-API-Key:…`) and namespaced per rule, so an
  API key that happens to look like an IP doesn't share that IP's budget, and
  `/login` and `/search` don't share one either.

**Atomicity.** Every algorithm is one Lua script, so read, decide and write
happen as one step on the Redis server. A `GET` then `SET` from Go would let
two servers both see 99 and both allow the 100th request.

**Time.** The scripts read time from Redis, not the caller. Three servers with
clocks 200ms apart would otherwise disagree about which window they're in.

**Cluster.** Keys are wrapped in `{hash tags}` so anything derived from a key
stays on one slot. Every script touches exactly one key.

**When Redis fails.** The limiter must not become the outage.

- Every Redis call has a 50ms budget.
- After a failure, `Fallback` skips Redis for a 5s cooldown, so a dead Redis
  doesn't add 50ms to every request. When the cooldown ends, one request
  probes Redis while the others stay local, so a still-dead Redis costs one
  request 50ms, not every request in flight.
- In the meantime each server enforces `limit / instances` locally, so the
  fleet stays near the global limit instead of failing open.
- If there's no fallback, the middleware fails closed (503) by default.
  `FailOpen` is opt-in, and it only applies to store errors. An invalid limit
  or cost is a bug and returns 500 either way, so a typo can't turn into an
  unlimited endpoint.

**Talking to clients.** Allowed responses carry `RateLimit-Limit`,
`RateLimit-Remaining` and `RateLimit-Reset`. A 429 carries `Retry-After`.
`retry.Transport` honours it, and adds jitter on top. Without the jitter,
every client that got `Retry-After: 2` comes back in the same instant and
trips the limit again: a self-inflicted thundering herd. With no header, it
uses capped exponential backoff with full jitter. It won't resend a body it
can't replay.

**Observability.** Allowed/limited/error counters and a `ratelimit_degraded`
flag are exported with `expvar` on a separate admin listener
(`127.0.0.1:9090`), not the public port. `OnAllowed` and `OnLimited` on
`httplimit.Options` replace the expvar counters with your own, e.g. Prometheus.

## Load test

Three servers behind nginx sharing one Redis 7 (`docker compose up`), on an
Apple M2 laptop with Docker Desktop. 64 workers for 10 seconds. nginx
round-robins, so requests for the same key keep landing on different servers.

Free tier, 10/s with burst 10, 50 keys:

| Algorithm | req/s | p50 | p99 | Allowed per key (min–max) | Ceiling |
|---|---|---|---|---|---|
| GCRA | 12,558 | 4.42ms | 16.63ms | 109–109 | 111 |
| Token bucket | 11,895 | 4.79ms | 15.39ms | 109–109 | 111 |
| Sliding window | 12,332 | 4.63ms | 14.28ms | 110–111 | 111 |
| Sliding log | 12,209 | 4.54ms | 18.31ms | 100–100 | 111 |
| Fixed window | 11,941 | 4.66ms | 17.14ms | 110–110 | 111 |

Pro tier, 100/s with burst 200, 20 keys, GCRA: 13,035 req/s, 1,195–1,196
allowed per key against a ceiling of 1,201.

In the GCRA run traffic split evenly (41,867 / 41,868 / 41,868 requests
across the three servers), and every one of the 50 keys still got exactly 109
requests, one short of the theoretical 10 + 10/s × 10s. The latency includes nginx and Docker Desktop networking on a laptop;
the limiter's share of it is one Redis round trip.

**Redis outage.** Same free-tier test for 15s, Redis stopped at 3s and started
at 8s. No errors and no 503s: each server logged the failure, switched to
local limits and went back to Redis after the cooldown. Per-key allowed was
159–162 against a single-burst ceiling of 161, so the load tester reports a
FAIL, and that is the honest result. Each switch gives every key a fresh
burst. Each server's local bucket starts full, and Redis came back empty
because it runs without persistence. Failing over trades a little accuracy
for availability. If that's not acceptable for an endpoint, fail closed there.

In-process store (`make bench`, on an Apple M2):

```
BenchmarkAllowOneKey-8     6765260    178.2 ns/op    0 B/op    0 allocs/op
BenchmarkAllowManyKeys-8  18073797     56.69 ns/op    0 B/op    0 allocs/op
```

Spreading keys over shards is roughly 3x faster than everyone fighting over one lock.

