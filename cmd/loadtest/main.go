// Command loadtest hammers the demo server with many API keys and checks
// that no key got more than its limit allows, whichever server answered.
package main

import (
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"sort"
	"sync"
	"time"
)

type sample struct {
	key      int
	status   int
	latency  time.Duration
	servedBy string
}

func main() {
	var (
		url      = flag.String("url", "http://localhost:8080/api/hello", "endpoint to hit")
		workers  = flag.Int("c", 64, "concurrent workers")
		duration = flag.Duration("d", 10*time.Second, "test duration")
		keys     = flag.Int("keys", 50, "distinct API keys")
		tier     = flag.String("tier", "free", "key prefix: free or pro")
		rate     = flag.Float64("rate", 10, "the tier's limit per second, for the ceiling check")
		burst    = flag.Int("burst", 10, "the tier's burst, for the ceiling check")
	)
	flag.Parse()

	client := &http.Client{
		Timeout:   5 * time.Second,
		Transport: &http.Transport{MaxIdleConnsPerHost: *workers, MaxConnsPerHost: *workers},
	}

	results := make([][]sample, *workers)
	deadline := time.Now().Add(*duration)
	start := time.Now()

	var wg sync.WaitGroup
	for w := range *workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := w; time.Now().Before(deadline); i += *workers {
				key := i % *keys
				req, _ := http.NewRequest(http.MethodGet, *url, nil)
				req.Header.Set("X-API-Key", fmt.Sprintf("%s-%d", *tier, key))

				t0 := time.Now()
				resp, err := client.Do(req)
				s := sample{key: key, latency: time.Since(t0)}
				if err == nil {
					io.Copy(io.Discard, resp.Body)
					resp.Body.Close()
					s.status, s.servedBy = resp.StatusCode, resp.Header.Get("X-Served-By")
				}
				results[w] = append(results[w], s)
			}
		}()
	}
	wg.Wait()
	elapsed := time.Since(start)

	report(slices.Concat(results...), elapsed, *keys, *rate, *burst)
}

func report(all []sample, elapsed time.Duration, keys int, rate float64, burst int) {
	statuses := map[int]int{}
	servers := map[string]int{}
	allowedPerKey := make([]int, keys)
	latencies := make([]time.Duration, 0, len(all))

	for _, s := range all {
		statuses[s.status]++
		if s.status == 0 {
			continue
		}
		servers[s.servedBy]++
		latencies = append(latencies, s.latency)
		if s.status == http.StatusOK {
			allowedPerKey[s.key]++
		}
	}
	slices.Sort(latencies)

	fmt.Printf("requests     %d in %s (%.0f req/s)\n", len(all), elapsed.Round(time.Millisecond), float64(len(all))/elapsed.Seconds())
	fmt.Printf("status       200=%d  429=%d  503=%d  errors=%d\n",
		statuses[200], statuses[429], statuses[503], statuses[0])
	fmt.Printf("latency      p50=%s  p90=%s  p99=%s  max=%s\n",
		pct(latencies, 50), pct(latencies, 90), pct(latencies, 99), pct(latencies, 100))

	names := make([]string, 0, len(servers))
	for n := range servers {
		names = append(names, n)
	}
	sort.Strings(names)
	fmt.Print("served by   ")
	for _, n := range names {
		fmt.Printf(" %s=%d", n, servers[n])
	}
	fmt.Println()

	ceiling := burst + int(rate*elapsed.Seconds()+1)
	worst := slices.Max(allowedPerKey)
	fmt.Printf("per key      allowed min=%d max=%d, ceiling burst+rate*t = %d\n",
		slices.Min(allowedPerKey), worst, ceiling)

	if worst > ceiling {
		fmt.Println("FAIL: a key got more than its limit")
		os.Exit(1)
	}
	fmt.Println("PASS: no key exceeded its limit")
}

func pct(sorted []time.Duration, p int) time.Duration {
	if len(sorted) == 0 {
		return 0
	}
	i := min(len(sorted)-1, len(sorted)*p/100)
	return sorted[i].Round(10 * time.Microsecond)
}
