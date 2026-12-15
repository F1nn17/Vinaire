// Command vinaire-loadtest drives a running Vinaire with many simultaneous "people" and reports latency and
// errors (Roadmap Phase 121). It only issues GET requests, so it changes nothing in any cluster. Each virtual
// user cycles through the paths it is given with a think time in between.
//
//	vinaire-loadtest -url http://localhost:8080 -users 200 -duration 60s \
//	    -paths /api/v1/namespaces,/api/v1/nodes,/api/v1/search?q=a
//
// Authentication: with AUTH_MODE=disabled nothing is needed; otherwise pass a valid session cookie with
// -cookie 'vinaire_session=…' (it is never printed).
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type result struct {
	path    string
	latency time.Duration
	status  int
	err     bool
}

type report struct {
	Users    int                `json:"users"`
	Duration string             `json:"duration"`
	Requests int                `json:"requests"`
	Errors   int                `json:"errors"`
	Non2xx   int                `json:"non2xx"`
	RPS      float64            `json:"requestsPerSecond"`
	P50      float64            `json:"p50ms"`
	P95      float64            `json:"p95ms"`
	P99      float64            `json:"p99ms"`
	Max      float64            `json:"maxms"`
	PerPath  map[string]pathRep `json:"perPath"`
	Bytes    int64              `json:"bytes"`
}

type pathRep struct {
	Requests int     `json:"requests"`
	P50      float64 `json:"p50ms"`
	P95      float64 `json:"p95ms"`
	Errors   int     `json:"errors"`
}

func ms(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

func pct(sorted []time.Duration, p float64) time.Duration {
	if len(sorted) == 0 {
		return 0
	}
	i := int(float64(len(sorted)-1) * p)
	return sorted[i]
}

func main() {
	base := flag.String("url", "http://localhost:8080", "Vinaire's address")
	users := flag.Int("users", 50, "simultaneous virtual users")
	dur := flag.Duration("duration", 30*time.Second, "how long to run")
	think := flag.Duration("think", 500*time.Millisecond, "pause between a user's requests")
	pathsFlag := flag.String("paths", "/api/v1/namespaces,/api/v1/nodes", "comma-separated GET paths")
	cookie := flag.String("cookie", os.Getenv("LOADTEST_COOKIE"), "session cookie header value (or LOADTEST_COOKIE)")
	cluster := flag.String("cluster", "", "X-Cluster header")
	asJSON := flag.Bool("json", false, "print the report as JSON")
	flag.Parse()

	paths := strings.Split(*pathsFlag, ",")
	client := &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{MaxIdleConnsPerHost: *users * 2, MaxConnsPerHost: *users * 2}}
	ctx, cancel := context.WithTimeout(context.Background(), *dur)
	defer cancel()

	var (
		mu      sync.Mutex
		results []result
		bytes   atomic.Int64
		wg      sync.WaitGroup
	)
	started := time.Now()
	for u := 0; u < *users; u++ {
		wg.Add(1)
		go func(u int) {
			defer wg.Done()
			time.Sleep(time.Duration(u) * (*dur / 10) / time.Duration(*users)) // spread the start over a tenth of the run
			for i := u; ctx.Err() == nil; i++ {
				p := paths[i%len(paths)]
				req, _ := http.NewRequestWithContext(ctx, http.MethodGet, *base+p, nil)
				if *cookie != "" {
					req.Header.Set("Cookie", *cookie)
				}
				if *cluster != "" {
					req.Header.Set("X-Cluster", *cluster)
				}
				t0 := time.Now()
				resp, err := client.Do(req)
				r := result{path: p, latency: time.Since(t0)}
				if err != nil {
					if ctx.Err() != nil {
						return
					}
					r.err = true
				} else {
					n, _ := io.Copy(io.Discard, resp.Body)
					resp.Body.Close()
					bytes.Add(n)
					r.status = resp.StatusCode
				}
				mu.Lock()
				results = append(results, r)
				mu.Unlock()
				select {
				case <-ctx.Done():
					return
				case <-time.After(*think):
				}
			}
		}(u)
	}
	wg.Wait()
	elapsed := time.Since(started)

	rep := report{Users: *users, Duration: elapsed.Round(time.Millisecond).String(), Requests: len(results), PerPath: map[string]pathRep{}, Bytes: bytes.Load()}
	var all []time.Duration
	per := map[string][]time.Duration{}
	perErr := map[string]int{}
	for _, r := range results {
		if r.err {
			rep.Errors++
			perErr[r.path]++
			continue
		}
		if r.status < 200 || r.status > 299 {
			rep.Non2xx++
			perErr[r.path]++
		}
		all = append(all, r.latency)
		per[r.path] = append(per[r.path], r.latency)
	}
	sort.Slice(all, func(i, j int) bool { return all[i] < all[j] })
	rep.RPS = float64(len(results)) / elapsed.Seconds()
	rep.P50, rep.P95, rep.P99 = ms(pct(all, .5)), ms(pct(all, .95)), ms(pct(all, .99))
	if len(all) > 0 {
		rep.Max = ms(all[len(all)-1])
	}
	for p, ls := range per {
		sort.Slice(ls, func(i, j int) bool { return ls[i] < ls[j] })
		rep.PerPath[p] = pathRep{Requests: len(ls), P50: ms(pct(ls, .5)), P95: ms(pct(ls, .95)), Errors: perErr[p]}
	}
	if *asJSON {
		b, _ := json.MarshalIndent(rep, "", "  ")
		fmt.Println(string(b))
		return
	}
	fmt.Printf("users %d, %s: %d requests (%.1f/s), %d transport errors, %d non-2xx, %.1f MiB\n", rep.Users, rep.Duration, rep.Requests, rep.RPS, rep.Errors, rep.Non2xx, float64(rep.Bytes)/1048576)
	fmt.Printf("latency  p50 %.1f ms  p95 %.1f ms  p99 %.1f ms  max %.1f ms\n", rep.P50, rep.P95, rep.P99, rep.Max)
	keys := make([]string, 0, len(rep.PerPath))
	for k := range rep.PerPath {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		v := rep.PerPath[k]
		fmt.Printf("  %-50s %6d req  p50 %7.1f ms  p95 %7.1f ms  errors %d\n", k, v.Requests, v.P50, v.P95, v.Errors)
	}
	if rep.Errors > 0 || rep.Non2xx > 0 {
		os.Exit(1)
	}
}
