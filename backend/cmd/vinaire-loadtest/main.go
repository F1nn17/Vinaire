// Command vinaire-loadtest drives a running Vinaire with many simultaneous "people" and reports latency and
// errors (Roadmap Phase 121). It only issues GET requests, so it changes nothing in any cluster. Each virtual
// user cycles through the paths it is given with a think time in between.
//
//	vinaire-loadtest -url http://localhost:8080 -users 200 -duration 60s \
//	    -paths /api/v1/namespaces,/api/v1/nodes,/api/v1/search?q=a
//
// Authentication: with AUTH_MODE=disabled nothing is needed; otherwise pass a valid session cookie with
// -cookie 'vinaire_session=…', or -tokens-file with one ServiceAccount token per line: every virtual user then
// signs in as its own person (Roadmap Phase 140). Neither is ever printed.
//
// ("%d" in the user name is the person's number.) -logs N and -exec N keep N log streams and N terminals open on the pods of -pods. LOADTEST_OIDC="user:password"
// signs everyone in through the OIDC provider Vinaire is set up with (a Keycloak login page) instead of with tokens.
// -clusters a,b sends each request, and each stream, to one of the clusters in turn.
//
// -websockets N also keeps N live-update streams open. -url takes several addresses separated by commas (one per
// replica); users are spread over them. "vinaire-loadtest compare" judges two sets of -json reports (see compare.go).
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math/rand/v2"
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
	People   int                `json:"people"` // distinct sign-ins (0: one shared cookie or none)
	Login    *loginRep          `json:"login,omitempty"`
	Streams  *streamRep         `json:"websockets,omitempty"`
	Logs     *logsRep           `json:"logs,omitempty"`
	Exec     *execRep           `json:"exec,omitempty"`
	OIDC     *oidcRep           `json:"oidc,omitempty"`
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
	P99      float64 `json:"p99ms"`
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
	if len(os.Args) > 1 && os.Args[1] == "compare" {
		os.Exit(runCompare(os.Args[2:], os.Stdout))
	}
	base := flag.String("url", "http://localhost:8080", "Vinaire's address, or several separated by commas")
	tokensFile := flag.String("tokens-file", "", "sign every user in with a token from this file (one per line)")
	xff := flag.Bool("forwarded-for", false, "give every user its own X-Forwarded-For (needs TRUSTED_PROXIES to name this machine)")
	sockets := flag.Int("websockets", 0, "live-update WebSockets to hold open during the run")
	users := flag.Int("users", 50, "simultaneous virtual users")
	dur := flag.Duration("duration", 30*time.Second, "how long to run")
	think := flag.Duration("think", 500*time.Millisecond, "pause between a user's requests (each pause is 50–150% of it)")
	pathsFlag := flag.String("paths", "/api/v1/namespaces,/api/v1/nodes", "comma-separated GET paths")
	cookie := flag.String("cookie", os.Getenv("LOADTEST_COOKIE"), "session cookie header value (or LOADTEST_COOKIE)")
	cluster := flag.String("cluster", "", "X-Cluster header")
	clustersFlag := flag.String("clusters", "", "comma-separated cluster names: requests and streams take them in turn")
	logStreams := flag.Int("logs", 0, "log streams to hold open (needs -pods)")
	execSessions := flag.Int("exec", 0, "terminals to hold open and type in (needs -pods)")
	podsFlag := flag.String("pods", "", "namespace/name of the pods for -logs and -exec, comma-separated")
	asJSON := flag.Bool("json", false, "print the report as JSON")
	flag.Parse()

	paths := strings.Split(*pathsFlag, ",")
	bases := strings.Split(*base, ",")
	client := &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{MaxIdleConnsPerHost: *users * 2, MaxConnsPerHost: *users * 2}}
	clusters := []string{*cluster}
	if *clustersFlag != "" {
		clusters = strings.Split(*clustersFlag, ",")
	}
	clusterOf := func(i int) string { return clusters[i%len(clusters)] }
	targets, err := parseTargets(*podsFlag)
	if err == nil && len(targets) == 0 && *logStreams+*execSessions > 0 {
		err = fmt.Errorf("-logs and -exec need -pods")
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	people := make([]person, max(*users, *sockets, *logStreams, *execSessions))
	for i := range people {
		people[i] = person{cookie: *cookie, base: bases[i%len(bases)]}
		if *xff {
			// 198.18.0.0/15 is set aside for benchmarks: an address inside a range listed in TRUSTED_PROXIES would be
			// read as one more proxy and skipped, and everyone would share one sign-in limit
			people[i].forwarded = fmt.Sprintf("198.18.%d.%d", i>>8&255, i&255)
		}
	}
	var login *loginRep
	distinct := 0
	var oidc *oidcRep
	if user, password, ok := strings.Cut(os.Getenv("LOADTEST_OIDC"), ":"); ok {
		login, oidc = signInOIDC(client, people, user, password)
		distinct = 1
		if strings.Contains(user, "%d") {
			distinct = len(people)
		}
		if login.Failed > 0 {
			fmt.Fprintf(os.Stderr, "%d of %d sign-ins failed (%s)\n", login.Failed, len(people), login.FirstError)
			os.Exit(2)
		}
	} else if *tokensFile != "" {
		tokens, err := readTokens(*tokensFile)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		login = signIn(client, people, tokens)
		distinct = min(len(tokens), len(people))
		if login.Failed > 0 {
			fmt.Fprintf(os.Stderr, "%d of %d sign-ins failed (%s)\n", login.Failed, len(people), login.FirstError)
			os.Exit(2)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), *dur)
	defer cancel()
	streams := holdStreams(ctx, people[:*sockets], clusterOf)
	logs := holdLogs(ctx, people[:*logStreams], targets, clusterOf)
	execs := holdExec(ctx, people[:*execSessions], targets, *think, clusterOf)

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
				me := people[u]
				req, _ := http.NewRequestWithContext(ctx, http.MethodGet, me.base+p, nil)
				me.apply(req.Header)
				if c := clusterOf(u + i); c != "" {
					req.Header.Set("X-Cluster", c)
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
				case <-time.After(*think/2 + rand.N(*think+1)): // #nosec G404 -- jitter of a load generator, not a secret
				}
			}
		}(u)
	}
	wg.Wait()
	elapsed := time.Since(started)

	rep := report{Users: *users, People: distinct, Login: login, Streams: streams(), Logs: logs(), Exec: execs(), OIDC: oidc, Duration: elapsed.Round(time.Millisecond).String(), Requests: len(results), PerPath: map[string]pathRep{}, Bytes: bytes.Load()}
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
		rep.PerPath[p] = pathRep{Requests: len(ls), P50: ms(pct(ls, .5)), P95: ms(pct(ls, .95)), P99: ms(pct(ls, .99)), Errors: perErr[p]}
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
	if l := rep.Login; l != nil {
		fmt.Printf("sign-in  %d users, %d people: p50 %.1f ms  p95 %.1f ms\n", l.Signed, rep.People, l.P50, l.P95)
	}
	if st := rep.Streams; st != nil {
		fmt.Printf("websockets  %d wanted, %d opened, %d closed by the server, %d events received, %d resyncs %v\n", st.Wanted, st.Opened, st.Dropped, st.Events, st.Resyncs, st.ByKind)
	}
	if l := rep.Logs; l != nil {
		fmt.Printf("logs  %d wanted, %d opened, %d closed by the server, %d lines, first line p50 %.0f ms p95 %.0f ms\n", l.Wanted, l.Opened, l.Dropped, l.Lines, l.FirstLine.P50, l.FirstLine.P95)
	}
	if e := rep.Exec; e != nil {
		fmt.Printf("exec  %d wanted, %d opened, %d closed by the server, %d commands answered, %d unanswered, p50 %.0f ms p95 %.0f ms\n", e.Wanted, e.Opened, e.Dropped, e.Commands, e.Failed, e.Answer.P50, e.Answer.P95)
	}
	for _, k := range keys {
		v := rep.PerPath[k]
		fmt.Printf("  %-50s %6d req  p50 %7.1f ms  p95 %7.1f ms  errors %d\n", k, v.Requests, v.P50, v.P95, v.Errors)
	}
	if rep.Errors > 0 || rep.Non2xx > 0 {
		os.Exit(1)
	}
}
