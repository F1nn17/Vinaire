// Scenarios beyond reads (Roadmap Phase 144): log streams, pod terminals and sign-in through an OIDC provider.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
)

// target is one pod the logs and terminal scenarios open.
type target struct{ namespace, name string }

func parseTargets(s string) ([]target, error) {
	var out []target
	for _, part := range strings.Split(s, ",") {
		if part = strings.TrimSpace(part); part == "" {
			continue
		}
		ns, name, ok := strings.Cut(part, "/")
		if !ok || ns == "" || name == "" {
			return nil, fmt.Errorf("-pods wants namespace/name, got %q", part)
		}
		out = append(out, target{ns, name})
	}
	return out, nil
}

type percentiles struct {
	P50 float64 `json:"p50ms"`
	P95 float64 `json:"p95ms"`
}

func summarise(d []time.Duration) percentiles {
	sort.Slice(d, func(i, j int) bool { return d[i] < d[j] })
	return percentiles{ms(pct(d, .5)), ms(pct(d, .95))}
}

type logsRep struct {
	Wanted    int         `json:"wanted"`
	Opened    int         `json:"opened"`
	Dropped   int         `json:"closedByServer"`
	Lines     int64       `json:"lines"`
	Errors    int64       `json:"errorLines"` // a line the server sent instead of the log
	FirstLine percentiles `json:"firstLine"`
}

type execRep struct {
	Wanted   int         `json:"wanted"`
	Opened   int         `json:"opened"`
	Dropped  int         `json:"closedByServer"`
	Commands int         `json:"commands"`
	Failed   int         `json:"failed"` // no answer within 10 s
	Answer   percentiles `json:"answer"`
}

func dialStream(ctx context.Context, p person, path string, cluster string) (*websocket.Conn, error) {
	u := "ws" + strings.TrimPrefix(p.base, "http") + path
	if cluster != "" {
		u += "?cluster=" + url.QueryEscape(cluster)
	}
	h := http.Header{}
	p.apply(h)
	h.Set("Origin", p.base)
	conn, resp, err := websocket.DefaultDialer.DialContext(ctx, u, h)
	if resp != nil && resp.Body != nil {
		resp.Body.Close()
	}
	return conn, err
}

// holdLogs keeps one log stream open per person until ctx ends.
func holdLogs(ctx context.Context, people []person, targets []target, cluster func(int) string) func() *logsRep {
	if len(people) == 0 {
		return func() *logsRep { return nil }
	}
	var (
		wg              sync.WaitGroup
		opened, dropped atomic.Int64
		lines, errLines atomic.Int64
		mu              sync.Mutex
		first           []time.Duration
	)
	for i, p := range people {
		wg.Add(1)
		go func(i int, p person) {
			defer wg.Done()
			t := targets[i%len(targets)]
			t0 := time.Now()
			conn, err := dialStream(ctx, p, "/api/v1/pods/"+t.namespace+"/"+t.name+"/logs", cluster(i))
			if err != nil {
				return
			}
			opened.Add(1)
			stop := context.AfterFunc(ctx, func() { conn.Close() })
			defer stop()
			defer conn.Close()
			seen := false
			for {
				_, raw, err := conn.ReadMessage()
				if err != nil {
					if ctx.Err() == nil {
						dropped.Add(1)
					}
					return
				}
				var l struct{ Level, Time string }
				if json.Unmarshal(raw, &l) == nil && l.Level == "ERROR" && l.Time == "" {
					errLines.Add(1)
					continue
				}
				lines.Add(1)
				if !seen {
					seen = true
					mu.Lock()
					first = append(first, time.Since(t0))
					mu.Unlock()
				}
			}
		}(i, p)
	}
	return func() *logsRep {
		wg.Wait()
		return &logsRep{Wanted: len(people), Opened: int(opened.Load()), Dropped: int(dropped.Load()), Lines: lines.Load(), Errors: errLines.Load(), FirstLine: summarise(first)}
	}
}

// holdExec keeps one terminal open per person and types a command every think; the answer is timed from the keystrokes
// to the output of the shell (the typed text itself holds quotes, so its echo is not mistaken for the answer).
func holdExec(ctx context.Context, people []person, targets []target, think time.Duration, cluster func(int) string) func() *execRep {
	if len(people) == 0 {
		return func() *execRep { return nil }
	}
	var (
		wg              sync.WaitGroup
		opened, dropped atomic.Int64
		commands, fails atomic.Int64
		mu              sync.Mutex
		answers         []time.Duration
	)
	for i, p := range people {
		wg.Add(1)
		go func(i int, p person) {
			defer wg.Done()
			t := targets[i%len(targets)]
			conn, err := dialStream(ctx, p, "/api/v1/pods/"+t.namespace+"/"+t.name+"/exec", cluster(i))
			if err != nil {
				return
			}
			opened.Add(1)
			stop := context.AfterFunc(ctx, func() { conn.Close() })
			defer stop()
			defer conn.Close()
			out := make(chan string, 64)
			gone := make(chan struct{})
			go func() {
				defer close(gone)
				for {
					_, raw, err := conn.ReadMessage()
					if err != nil {
						return
					}
					select {
					case out <- string(raw):
					case <-ctx.Done():
						return
					}
				}
			}()
			buf := ""
			for n := 0; ; n++ {
				want := fmt.Sprintf("vl%dx%d", i, n)
				cmd, _ := json.Marshal(map[string]string{"type": "stdin", "data": fmt.Sprintf("echo v\"\"l%dx%d\n", i, n)})
				t0 := time.Now()
				if conn.WriteMessage(websocket.TextMessage, cmd) != nil {
					if ctx.Err() == nil {
						dropped.Add(1)
					}
					return
				}
				deadline := time.After(10 * time.Second)
				for !strings.Contains(buf, want) {
					select {
					case s := <-out:
						buf += s
						if len(buf) > 4096 {
							buf = buf[len(buf)-2048:]
						}
						continue
					case <-gone:
						if ctx.Err() == nil {
							dropped.Add(1)
						}
						return
					case <-ctx.Done():
						return
					case <-deadline:
						fails.Add(1)
					}
					break
				}
				if strings.Contains(buf, want) {
					commands.Add(1)
					mu.Lock()
					answers = append(answers, time.Since(t0))
					mu.Unlock()
				}
				select {
				case <-ctx.Done():
					return
				case <-gone:
					if ctx.Err() == nil {
						dropped.Add(1)
					}
					return
				case <-time.After(think):
				}
			}
		}(i, p)
	}
	return func() *execRep {
		wg.Wait()
		return &execRep{Wanted: len(people), Opened: int(opened.Load()), Dropped: int(dropped.Load()), Commands: int(commands.Load()), Failed: int(fails.Load()), Answer: summarise(answers)}
	}
}

// oidcRep splits a sign-in through an identity provider into what Vinaire does and what the provider does.
type oidcRep struct {
	Start    percentiles `json:"vinaireLogin"`    // GET /auth/oidc/login
	Provider percentiles `json:"provider"`        // the provider's form and password check
	Callback percentiles `json:"vinaireCallback"` // GET /auth/oidc/callback: code exchange, verification, session
}

var formAction = regexp.MustCompile(`<form[^>]+id="kc-form-login"[^>]+action="([^"]+)"`)

// oidcSignIn walks the authorization-code flow of a Keycloak login page like a browser. Neither the password nor a
// cookie is printed.
func oidcSignIn(client *http.Client, p person, user, password string) (cookie string, start, provider, callback time.Duration, err error) {
	noRedirect := &http.Client{Timeout: client.Timeout, Transport: client.Transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	do := func(method, to string, body string, cookies []*http.Cookie, vinaire bool) (*http.Response, []byte, error) {
		req, err := http.NewRequest(method, to, strings.NewReader(body))
		if err != nil {
			return nil, nil, err
		}
		if vinaire && p.forwarded != "" {
			req.Header.Set("X-Forwarded-For", p.forwarded)
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		for _, c := range cookies {
			req.AddCookie(&http.Cookie{Name: c.Name, Value: c.Value}) // #nosec G124 -- a cookie the load generator sends back; the attributes belong to the response that set it
		}
		resp, err := noRedirect.Do(req)
		if err != nil {
			return nil, nil, err
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return resp, b, err
	}
	step := func(what string, resp *http.Response, want int) error {
		if resp.StatusCode != want {
			return fmt.Errorf("%s answered %d", what, resp.StatusCode)
		}
		return nil
	}

	t0 := time.Now()
	resp, _, err := do(http.MethodGet, p.base+"/api/v1/auth/oidc/login", "", nil, true)
	if err != nil {
		return
	}
	start = time.Since(t0)
	if err = step("Vinaire's login", resp, http.StatusFound); err != nil {
		return
	}
	pending := resp.Cookies()

	t0 = time.Now()
	resp2, page, err := do(http.MethodGet, resp.Header.Get("Location"), "", nil, false)
	if err != nil {
		return
	}
	if err = step("the provider's page", resp2, http.StatusOK); err != nil {
		return
	}
	m := formAction.FindSubmatch(page)
	if m == nil {
		err = fmt.Errorf("the provider's page holds no login form")
		return
	}
	form := url.Values{"username": {user}, "password": {password}, "credentialId": {""}}
	resp3, _, err := do(http.MethodPost, html.UnescapeString(string(m[1])), form.Encode(), resp2.Cookies(), false)
	if err != nil {
		return
	}
	provider = time.Since(t0)
	if err = step("the provider's password check", resp3, http.StatusFound); err != nil {
		return
	}

	t0 = time.Now()
	resp4, _, err := do(http.MethodGet, resp3.Header.Get("Location"), "", pending, true)
	if err != nil {
		return
	}
	callback = time.Since(t0)
	for _, c := range resp4.Cookies() {
		if c.Name == "vinaire_session" && c.Value != "" {
			return c.Name + "=" + c.Value, start, provider, callback, nil
		}
	}
	err = fmt.Errorf("the callback answered %d without a session cookie", resp4.StatusCode)
	return
}

// signInOIDC signs every person in through the provider, a few at a time. "%d" in the user name is the person's number
// (from 1): Vinaire holds at most 10 sessions per identity, so many people need many users.
func signInOIDC(client *http.Client, people []person, user, password string) (*loginRep, *oidcRep) {
	var (
		mu                        sync.Mutex
		wg                        sync.WaitGroup
		total, start, prov, callb []time.Duration
		rep                       = &loginRep{}
	)
	slots := make(chan struct{}, 10)
	for i := range people {
		wg.Add(1)
		slots <- struct{}{}
		go func(i int) {
			defer func() { <-slots; wg.Done() }()
			cookie, a, b, c, err := oidcSignIn(client, people[i], strings.Replace(user, "%d", strconv.Itoa(i+1), 1), password)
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
			people[i].cookie = cookie
			start, prov, callb, total = append(start, a), append(prov, b), append(callb, c), append(total, a+b+c)
		}(i)
	}
	wg.Wait()
	s := summarise(total)
	rep.P50, rep.P95 = s.P50, s.P95
	return rep, &oidcRep{Start: summarise(start), Provider: summarise(prov), Callback: summarise(callb)}
}
