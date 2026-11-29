package httplimit

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Vasant18/ratelimiter"
	"github.com/Vasant18/ratelimiter/memory"
)

var ok = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ok")) })

func newStore(t *testing.T) *memory.Store {
	s := memory.New(memory.WithCleanupInterval(0))
	t.Cleanup(s.Close)
	return s
}

func get(h http.Handler, mutate func(*http.Request)) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.RemoteAddr = "203.0.113.7:51000"
	if mutate != nil {
		mutate(r)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestHeadersAnd429(t *testing.T) {
	h := New(Options{
		Limiter: newStore(t),
		Key:     RemoteIP,
		Limit:   func(*http.Request) ratelimit.Limit { return ratelimit.PerMinute(2) },
	})(ok)

	w := get(h, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("status %d", w.Code)
	}
	if got := w.Header().Get("RateLimit-Limit"); got != "2" {
		t.Fatalf("RateLimit-Limit = %q", got)
	}
	if got := w.Header().Get("RateLimit-Remaining"); got != "1" {
		t.Fatalf("RateLimit-Remaining = %q", got)
	}

	get(h, nil)
	w = get(h, nil)
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("status %d, want 429", w.Code)
	}
	if got := w.Header().Get("Retry-After"); got != "30" {
		t.Fatalf("Retry-After = %q, want 30", got)
	}
	if got := w.Header().Get("RateLimit-Remaining"); got != "0" {
		t.Fatalf("RateLimit-Remaining = %q", got)
	}
}

func TestTiers(t *testing.T) {
	h := New(Options{
		Limiter: newStore(t),
		Key:     Header("X-API-Key", knownKeys("free-key", "pro-key")),
		Limit: func(r *http.Request) ratelimit.Limit {
			if r.Header.Get("X-API-Key") == "pro-key" {
				return ratelimit.PerMinute(5)
			}
			return ratelimit.PerMinute(1)
		},
	})(ok)

	count := func(key string) int {
		n := 0
		for range 10 {
			if get(h, func(r *http.Request) { r.Header.Set("X-API-Key", key) }).Code == http.StatusOK {
				n++
			}
		}
		return n
	}
	if got := count("free-key"); got != 1 {
		t.Fatalf("free tier allowed %d, want 1", got)
	}
	if got := count("pro-key"); got != 5 {
		t.Fatalf("pro tier allowed %d, want 5", got)
	}
}

func TestRulesDoNotShareState(t *testing.T) {
	store := newStore(t)
	limit := func(*http.Request) ratelimit.Limit { return ratelimit.PerMinute(1) }
	login := New(Options{Limiter: store, Name: "login", Key: RemoteIP, Limit: limit})(ok)
	search := New(Options{Limiter: store, Name: "search", Key: RemoteIP, Limit: limit})(ok)

	if get(login, nil).Code != http.StatusOK || get(search, nil).Code != http.StatusOK {
		t.Fatal("each rule should have its own budget")
	}
}

type brokenLimiter struct{}

func (brokenLimiter) AllowN(context.Context, string, ratelimit.Limit, int) (ratelimit.Result, error) {
	return ratelimit.Result{}, errors.New("redis: connection refused")
}

func TestFailClosedAndFailOpen(t *testing.T) {
	limit := func(*http.Request) ratelimit.Limit { return ratelimit.PerMinute(1) }
	var logged int

	closed := New(Options{Limiter: brokenLimiter{}, Key: RemoteIP, Limit: limit})(ok)
	if w := get(closed, nil); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("fail closed: status %d, want 503", w.Code)
	}

	open := New(Options{
		Limiter:  brokenLimiter{},
		Key:      RemoteIP,
		Limit:    limit,
		FailOpen: true,
		OnError:  func(*http.Request, error) { logged++ },
	})(ok)
	if w := get(open, nil); w.Code != http.StatusOK {
		t.Fatalf("fail open: status %d, want 200", w.Code)
	}
	if logged != 1 {
		t.Fatal("OnError was not called")
	}
}

func TestCostTooHighIs413(t *testing.T) {
	h := New(Options{
		Limiter: newStore(t),
		Key:     RemoteIP,
		Limit:   func(*http.Request) ratelimit.Limit { return ratelimit.PerMinute(10) },
		Cost:    func(*http.Request) int { return 50 },
	})(ok)
	if w := get(h, nil); w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status %d, want 413", w.Code)
	}
}

func TestBadConfigNeverFailsOpen(t *testing.T) {
	cases := map[string]Options{
		"invalid limit": {Limit: func(*http.Request) ratelimit.Limit { return ratelimit.Limit{} }},
		"zero cost": {
			Limit: func(*http.Request) ratelimit.Limit { return ratelimit.PerMinute(10) },
			Cost:  func(*http.Request) int { return 0 },
		},
	}
	for name, o := range cases {
		o.Limiter, o.Key, o.FailOpen = newStore(t), RemoteIP, true
		if w := get(New(o)(ok), nil); w.Code != http.StatusInternalServerError {
			t.Errorf("%s: status %d, want 500 even with FailOpen", name, w.Code)
		}
	}
}

func TestMissingKeyIs400(t *testing.T) {
	h := New(Options{
		Limiter: newStore(t),
		Key:     Header("X-API-Key", knownKeys("abc")),
		Limit:   func(*http.Request) ratelimit.Limit { return ratelimit.PerMinute(10) },
	})(ok)
	if w := get(h, nil); w.Code != http.StatusBadRequest {
		t.Fatalf("status %d, want 400", w.Code)
	}
}

func TestRetryAfterRoundsUp(t *testing.T) {
	if got := ceilSeconds(1100 * time.Millisecond); got != 2 {
		t.Fatalf("ceilSeconds(1.1s) = %d", got)
	}
}

func TestHooksSeeEveryDecision(t *testing.T) {
	var allowed, limited []ratelimit.Result
	o := Options{
		Limiter:   newStore(t),
		Name:      "hooks",
		Key:       RemoteIP,
		Limit:     func(*http.Request) ratelimit.Limit { return ratelimit.PerMinute(2) },
		OnAllowed: func(_ *http.Request, res ratelimit.Result) { allowed = append(allowed, res) },
		OnLimited: func(_ *http.Request, res ratelimit.Result) { limited = append(limited, res) },
	}
	h := New(o)(ok)
	for range 3 {
		get(h, nil)
	}
	if len(allowed) != 2 || len(limited) != 1 {
		t.Fatalf("allowed=%d limited=%d, want 2 and 1", len(allowed), len(limited))
	}
	if limited[0].Allowed || limited[0].RetryAfter <= 0 {
		t.Fatalf("limited result = %+v", limited[0])
	}

	o.Cost = func(*http.Request) int { return 50 }
	limited = nil
	if w := get(New(o)(ok), nil); w.Code != http.StatusRequestEntityTooLarge || len(limited) != 1 {
		t.Fatalf("cost too high: status %d, OnLimited calls %d", w.Code, len(limited))
	}
	if limited[0].Limit != ratelimit.PerMinute(2) {
		t.Fatalf("413 result should carry the limit, got %+v", limited[0].Limit)
	}
}

func TestExpvarCountsWithoutHooks(t *testing.T) {
	h := New(Options{
		Limiter: newStore(t),
		Name:    "expvar-default",
		Key:     RemoteIP,
		Limit:   func(*http.Request) ratelimit.Limit { return ratelimit.PerMinute(1) },
	})(ok)
	get(h, nil)
	get(h, nil)
	if got := stats.Get("expvar-default.allowed"); got == nil || got.String() != "1" {
		t.Fatalf("allowed counter = %v", got)
	}
	if got := stats.Get("expvar-default.limited"); got == nil || got.String() != "1" {
		t.Fatalf("limited counter = %v", got)
	}

	hooked := New(Options{
		Limiter:   newStore(t),
		Name:      "expvar-hooked",
		Key:       RemoteIP,
		Limit:     func(*http.Request) ratelimit.Limit { return ratelimit.PerMinute(1) },
		OnAllowed: func(*http.Request, ratelimit.Result) {},
		OnLimited: func(*http.Request, ratelimit.Result) {},
	})(ok)
	get(hooked, nil)
	get(hooked, nil)
	if stats.Get("expvar-hooked.allowed") != nil || stats.Get("expvar-hooked.limited") != nil {
		t.Fatal("hooks should replace the expvar counters")
	}
}
