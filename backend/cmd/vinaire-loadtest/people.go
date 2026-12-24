package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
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

// person is one virtual user: which replica it talks to and who it is.
type person struct {
	base      string
	cookie    string
	forwarded string
}

func (p person) apply(h http.Header) {
	if p.cookie != "" {
		h.Set("Cookie", p.cookie)
	}
	if p.forwarded != "" {
		h.Set("X-Forwarded-For", p.forwarded)
	}
}

type loginRep struct {
	Signed     int     `json:"signedIn"`
	Failed     int     `json:"failed"`
	P50        float64 `json:"p50ms"`
	P95        float64 `json:"p95ms"`
	FirstError string  `json:"firstError,omitempty"`
}

func readTokens(path string) ([]string, error) {
	f, err := os.Open(path) // #nosec G304 -- the operator of the load test names the file
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 64<<10)
	for sc.Scan() {
		if t := strings.TrimSpace(sc.Text()); t != "" {
			out = append(out, t)
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, errors.New("the tokens file holds no token")
	}
	return out, nil
}

// signIn gives every person a session of their own, a few at a time, and measures what a sign-in costs.
// The token goes only into the request body; neither it nor the cookie is ever printed.
func signIn(client *http.Client, people []person, tokens []string) *loginRep {
	var (
		mu  sync.Mutex
		wg  sync.WaitGroup
		lat []time.Duration
		rep = &loginRep{}
	)
	slots := make(chan struct{}, 10)
	for i := range people {
		wg.Add(1)
		slots <- struct{}{}
		go func(i int) {
			defer func() { <-slots; wg.Done() }()
			cookie, took, err := signInOne(client, people[i], tokens[i%len(tokens)])
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				rep.Failed++
				if rep.FirstError == "" {
					rep.FirstError = err.Error()
				}
				return
			}
			rep.Signed++
			lat = append(lat, took)
			people[i].cookie = cookie
		}(i)
	}
	wg.Wait()
	sort.Slice(lat, func(i, j int) bool { return lat[i] < lat[j] })
	rep.P50, rep.P95 = ms(pct(lat, .5)), ms(pct(lat, .95))
	return rep
}

func signInOne(client *http.Client, p person, token string) (string, time.Duration, error) {
	body, _ := json.Marshal(map[string]string{"token": token})
	req, err := http.NewRequest(http.MethodPost, p.base+"/api/v1/auth/login", bytes.NewReader(body))
	if err != nil {
		return "", 0, err
	}
	p.apply(req.Header)
	req.Header.Set("Content-Type", "application/json")
	t0 := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		return "", 0, err
	}
	defer resp.Body.Close()
	answer, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
	_, _ = io.Copy(io.Discard, resp.Body)
	took := time.Since(t0)
	for _, c := range resp.Cookies() {
		if c.Name == "vinaire_session" && c.Value != "" {
			return c.Name + "=" + c.Value, took, nil
		}
	}
	return "", 0, fmt.Errorf("sign-in answered %d without a session cookie: %s", resp.StatusCode, strings.TrimSpace(string(answer)))
}

type streamRep struct {
	Wanted  int              `json:"wanted"`
	Opened  int              `json:"opened"`
	Dropped int              `json:"closedByServer"` // streams that ended before the run did
	Events  int64            `json:"events"`         // live updates received, over all sockets
	Resyncs int64            `json:"resyncs"`        // "fetch the list again" messages: the server could not deliver something
	ByKind  map[string]int64 `json:"eventsByKind,omitempty"`
}

// holdStreams keeps one live-update WebSocket open per person until ctx ends; the returned function waits for
// them to close and says what happened (nil when none were asked for).
func holdStreams(ctx context.Context, people []person, cluster func(int) string) func() *streamRep {
	if len(people) == 0 {
		return func() *streamRep { return nil }
	}
	var (
		wg              sync.WaitGroup
		opened, dropped atomic.Int64
		events, resyncs atomic.Int64
		mu              sync.Mutex
		byKind          = map[string]int64{}
	)
	for i, p := range people {
		wg.Add(1)
		go func(i int, p person) {
			defer wg.Done()
			mine := map[string]int64{}
			defer func() {
				mu.Lock()
				defer mu.Unlock()
				for k, n := range mine {
					byKind[k] += n
				}
			}()
			conn, err := dialStream(ctx, p, "/api/v1/stream/workloads", cluster(i))
			if err != nil {
				return
			}
			opened.Add(1)
			stop := context.AfterFunc(ctx, func() { conn.Close() })
			defer stop()
			defer conn.Close()
			for {
				_, raw, err := conn.ReadMessage()
				if err != nil {
					if ctx.Err() == nil {
						dropped.Add(1)
					}
					return
				}
				var e struct{ Type, Kind string }
				if json.Unmarshal(raw, &e) != nil {
					continue
				}
				if e.Type == "resync" {
					resyncs.Add(1)
					continue
				}
				events.Add(1)
				mine[e.Kind+"/"+e.Type]++
			}
		}(i, p)
	}
	return func() *streamRep {
		wg.Wait()
		return &streamRep{Wanted: len(people), Opened: int(opened.Load()), Dropped: int(dropped.Load()), Events: events.Load(), Resyncs: resyncs.Load(), ByKind: byKind}
	}
}
