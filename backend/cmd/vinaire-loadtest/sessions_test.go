package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// fakeVinaire answers the streams and the OIDC flow the way the load tool expects them, and plays the provider too.
func fakeVinaire(t *testing.T) *httptest.Server {
	t.Helper()
	var srv *httptest.Server
	up := websocket.Upgrader{}
	socket := func(w http.ResponseWriter, r *http.Request, serve func(*websocket.Conn)) {
		conn, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		serve(conn)
	}
	drain := func(c *websocket.Conn) {
		for {
			if _, _, err := c.ReadMessage(); err != nil {
				return
			}
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/stream/workloads", func(w http.ResponseWriter, r *http.Request) {
		socket(w, r, func(c *websocket.Conn) {
			_ = c.WriteJSON(map[string]string{"type": "modified", "kind": "pods"})
			_ = c.WriteJSON(map[string]string{"type": "resync"})
			drain(c)
		})
	})
	mux.HandleFunc("/api/v1/pods/ns/a/logs", func(w http.ResponseWriter, r *http.Request) {
		socket(w, r, func(c *websocket.Conn) {
			_ = c.WriteJSON(map[string]string{"level": "ERROR"})
			_ = c.WriteJSON(map[string]string{"level": "INFO", "time": "now"})
			drain(c)
		})
	})
	mux.HandleFunc("/api/v1/pods/ns/a/exec", func(w http.ResponseWriter, r *http.Request) {
		socket(w, r, func(c *websocket.Conn) {
			for {
				_, raw, err := c.ReadMessage()
				if err != nil {
					return
				}
				var m struct{ Data string }
				if json.Unmarshal(raw, &m) != nil {
					return
				}
				// what the shell prints for: echo v""l0x0
				out := strings.ReplaceAll(strings.TrimPrefix(m.Data, "echo "), `""`, "")
				_ = c.WriteMessage(websocket.TextMessage, []byte(out))
			}
		})
	})
	mux.HandleFunc("/api/v1/auth/oidc/login", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, srv.URL+"/provider", http.StatusFound)
	})
	mux.HandleFunc("/provider", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `<form id="kc-form-login" action="%s/check?a=1&amp;b=2" method="post">`, srv.URL)
	})
	mux.HandleFunc("/check", func(w http.ResponseWriter, r *http.Request) {
		if r.PostFormValue("password") != "right" || r.URL.Query().Get("b") != "2" {
			w.WriteHeader(http.StatusOK) // the form again
			return
		}
		http.Redirect(w, r, srv.URL+"/api/v1/auth/oidc/callback", http.StatusFound)
	})
	mux.HandleFunc("/api/v1/auth/oidc/callback", func(w http.ResponseWriter, r *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: "vinaire_session", Value: "s", HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode})
		http.Redirect(w, r, "/", http.StatusFound)
	})
	srv = httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func TestParseTargets(t *testing.T) {
	got, err := parseTargets(" ns/a, ,ns/b")
	if err != nil || len(got) != 2 || got[1] != (target{"ns", "b"}) {
		t.Fatalf("got %v, %v", got, err)
	}
	for _, bad := range []string{"a", "/a", "ns/"} {
		if _, err := parseTargets(bad); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}

func TestStreamsLogsAndTerminalsAreCounted(t *testing.T) {
	srv := fakeVinaire(t)
	people := []person{{base: srv.URL, forwarded: "10.0.0.1"}}
	none := func(int) string { return "" }
	pods := []target{{"ns", "a"}}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	streams := holdStreams(ctx, people, none)
	logs := holdLogs(ctx, people, pods, none)
	execs := holdExec(ctx, people, pods, 10*time.Millisecond, none)

	if s := streams(); s.Opened != 1 || s.Events != 1 || s.Resyncs != 1 || s.Dropped != 0 || s.ByKind["pods/modified"] != 1 {
		t.Errorf("streams: %+v", s)
	}
	if l := logs(); l.Opened != 1 || l.Lines != 1 || l.Errors != 1 || l.Dropped != 0 {
		t.Errorf("logs: %+v", l)
	}
	if e := execs(); e.Opened != 1 || e.Commands == 0 || e.Failed != 0 || e.Dropped != 0 {
		t.Errorf("exec: %+v", e)
	}
	if holdStreams(ctx, nil, none)() != nil || holdLogs(ctx, nil, pods, none)() != nil || holdExec(ctx, nil, pods, time.Second, none)() != nil {
		t.Error("a scenario nobody asked for has a report")
	}
}

func TestSignInThroughTheProvider(t *testing.T) {
	srv := fakeVinaire(t)
	client := &http.Client{Timeout: 5 * time.Second}
	people := []person{{base: srv.URL, forwarded: "10.0.0.1"}}

	rep, split := signInOIDC(client, people, "u%d", "right")
	if rep.Signed != 1 || rep.Failed != 0 || split == nil || people[0].cookie != "vinaire_session=s" {
		t.Fatalf("%+v %+v cookie %q", rep, split, people[0].cookie)
	}
	rep, _ = signInOIDC(client, []person{{base: srv.URL}}, "u%d", "wrong")
	if rep.Signed != 0 || rep.Failed != 1 || !strings.Contains(rep.FirstError, "password check") {
		t.Fatalf("a refused password: %+v", rep)
	}
}
