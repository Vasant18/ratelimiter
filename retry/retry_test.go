package retry

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// limitedServer answers 429 for the first n requests, then 200.
func limitedServer(t *testing.T, n int32, retryAfter string) (*httptest.Server, *atomic.Int32) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if hits.Add(1) <= n {
			if retryAfter != "" {
				w.Header().Set("Retry-After", retryAfter)
			}
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		w.Write(body)
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

func recordingTransport(delays *[]time.Duration) *Transport {
	return &Transport{
		sleep: func(_ context.Context, d time.Duration) error {
			*delays = append(*delays, d)
			return nil
		},
		jitter: func() float64 { return 0.5 },
	}
}

func TestRetriesUntilSuccess(t *testing.T) {
	srv, hits := limitedServer(t, 2, "")
	var delays []time.Duration
	client := &http.Client{Transport: recordingTransport(&delays)}

	resp, err := client.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || hits.Load() != 3 {
		t.Fatalf("status %d after %d hits", resp.StatusCode, hits.Load())
	}

	// Full jitter with rand=0.5: half of 100ms, then half of 200ms.
	want := []time.Duration{50 * time.Millisecond, 100 * time.Millisecond}
	if len(delays) != 2 || delays[0] != want[0] || delays[1] != want[1] {
		t.Fatalf("delays = %v, want %v", delays, want)
	}
}

func TestHonoursRetryAfterWithJitter(t *testing.T) {
	srv, _ := limitedServer(t, 1, "2")
	var delays []time.Duration
	client := &http.Client{Transport: recordingTransport(&delays)}

	resp, err := client.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if len(delays) != 1 || delays[0] != 2*time.Second+50*time.Millisecond {
		t.Fatalf("delays = %v, want [2.05s]", delays)
	}
}

func TestGivesUpAfterMaxRetries(t *testing.T) {
	srv, hits := limitedServer(t, 100, "")
	var delays []time.Duration
	tr := recordingTransport(&delays)
	tr.MaxRetries = 2
	client := &http.Client{Transport: tr}

	resp, err := client.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusTooManyRequests || hits.Load() != 3 {
		t.Fatalf("status %d after %d hits, want 429 after 3", resp.StatusCode, hits.Load())
	}
}

func TestDoesNotWaitLongerThanMaxDelay(t *testing.T) {
	srv, hits := limitedServer(t, 1, "3600")
	var delays []time.Duration
	client := &http.Client{Transport: recordingTransport(&delays)}

	resp, err := client.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusTooManyRequests || hits.Load() != 1 || len(delays) != 0 {
		t.Fatal("a Retry-After beyond MaxDelay should go straight back to the caller")
	}
}

func TestReplaysBody(t *testing.T) {
	srv, _ := limitedServer(t, 1, "")
	var delays []time.Duration
	client := &http.Client{Transport: recordingTransport(&delays)}

	resp, err := client.Post(srv.URL, "text/plain", strings.NewReader("hello"))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if string(body) != "hello" {
		t.Fatalf("body on retry = %q", body)
	}
}

func TestDoesNotRetryUnreplayableBody(t *testing.T) {
	srv, hits := limitedServer(t, 1, "")
	var delays []time.Duration
	client := &http.Client{Transport: recordingTransport(&delays)}

	req, _ := http.NewRequest(http.MethodPost, srv.URL, io.NopCloser(strings.NewReader("once")))
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if hits.Load() != 1 {
		t.Fatalf("hits = %d, a one-shot body must not be resent", hits.Load())
	}
}

func TestContextCancelStopsWaiting(t *testing.T) {
	srv, _ := limitedServer(t, 100, "")
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	client := &http.Client{Transport: &Transport{BaseDelay: time.Hour, MaxDelay: time.Hour}}
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil)

	start := time.Now()
	if _, err := client.Do(req); err == nil {
		t.Fatal("want a context error")
	}
	if time.Since(start) > time.Second {
		t.Fatal("kept sleeping after the context was cancelled")
	}
}

func TestParseRetryAfter(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	cases := map[string]time.Duration{
		"0":                             0,
		"120":                           2 * time.Minute,
		"Thu, 01 Jan 2026 12:00:30 GMT": 30 * time.Second,
		"Thu, 01 Jan 2026 11:00:00 GMT": 0,
	}
	for v, want := range cases {
		got, ok := parseRetryAfter(v, now)
		if !ok || got != want {
			t.Errorf("parseRetryAfter(%q) = %s, %v; want %s", v, got, ok, want)
		}
	}
	for _, bad := range []string{"", "-1", "soon"} {
		if _, ok := parseRetryAfter(bad, now); ok {
			t.Errorf("parseRetryAfter(%q) should fail", bad)
		}
	}
}
