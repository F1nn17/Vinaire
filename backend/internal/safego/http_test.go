package safego

import (
	"bytes"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
)

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// serve runs the middleware on a real server and returns what net/http itself would have printed.
func serve(t *testing.T, routes func(chi.Router)) (*httptest.Server, *lockedBuffer) {
	t.Helper()
	r := chi.NewRouter()
	r.Use(middleware.RequestID)
	r.Use(Recoverer)
	routes(r)
	serverLog := &lockedBuffer{}
	s := httptest.NewUnstartedServer(r)
	s.Config.ErrorLog = log.New(serverLog, "", 0)
	s.Start()
	t.Cleanup(s.Close)
	return s, serverLog
}

func TestAPanickingRequestIs500AndItsValueIsNowhere(t *testing.T) {
	logged := captureLog(t)
	var places []string
	SetObserver(func(where string) { places = append(places, where) })
	t.Cleanup(func() { SetObserver(nil) })
	s, serverLog := serve(t, func(r chi.Router) {
		r.Route("/api", func(r chi.Router) {
			r.Post("/things/{name}", func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Disposition", "attachment")
				panic("manifest SECRET-1")
			})
		})
	})

	req, _ := http.NewRequest(http.MethodPost, s.URL+"/api/things/SECRET-2?q=SECRET-3", strings.NewReader("SECRET-4"))
	req.Header.Set("Authorization", "Bearer SECRET-5")
	req.Header.Set("X-Request-Id", "req-42")
	res, err := s.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	if res.StatusCode != http.StatusInternalServerError || string(body) != "{\"error\":\"internal error\"}\n" {
		t.Errorf("answer: %d %q", res.StatusCode, body)
	}
	if res.Header.Get("Content-Type") != "application/json" || res.Header.Get("Content-Disposition") != "" {
		t.Errorf("headers: %v", res.Header)
	}
	out := logged.String()
	if strings.Contains(out+serverLog.String(), "SECRET") {
		t.Fatalf("request data is in the log: %s %s", out, serverLog)
	}
	for _, want := range []string{"where=request", "a value of type string", "request_id=req-42", "route=/api/things/{name}", "http_test.go"} {
		if !strings.Contains(out, want) {
			t.Errorf("log lacks %q: %s", want, out)
		}
	}
	if len(places) != 1 || places[0] != Request {
		t.Error("counted:", places)
	}
}

func TestARuntimeErrorOfARequestIsQuoted(t *testing.T) {
	logged := captureLog(t)
	s, _ := serve(t, func(r chi.Router) {
		r.Get("/x", func(http.ResponseWriter, *http.Request) {
			var m map[string]int
			m["a"] = 1
		})
	})
	res, err := s.Client().Get(s.URL + "/x")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if !strings.Contains(logged.String(), "assignment to entry in nil map") {
		t.Error(logged.String())
	}
}

func TestAStartedResponseIsNotWrittenAgain(t *testing.T) {
	captureLog(t)
	s, serverLog := serve(t, func(r chi.Router) {
		r.Get("/written", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, "part")
			panic("x")
		})
		r.Get("/flushed", func(w http.ResponseWriter, _ *http.Request) {
			w.(http.Flusher).Flush()
			panic("x")
		})
	})
	for path, want := range map[string]string{"/written": "part", "/flushed": ""} {
		res, err := s.Client().Get(s.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if res.StatusCode != http.StatusOK || string(body) != want {
			t.Errorf("%s: %d %q", path, res.StatusCode, body)
		}
	}
	if serverLog.String() != "" {
		t.Error(serverLog)
	}
}

func TestATakenOverConnectionIsNotWrittenTo(t *testing.T) {
	logged := captureLog(t)
	done := make(chan struct{})
	h := Recoverer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		_, _ = io.WriteString(conn, "HTTP/1.1 200 OK\r\nContent-Length: 2\r\nConnection: close\r\n\r\nok")
		panic("x")
	}))
	serverLog := &lockedBuffer{}
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(done) // after the recovery is over
		h.ServeHTTP(w, r)
	}))
	s.Config.ErrorLog = log.New(serverLog, "", 0)
	s.Start()
	t.Cleanup(s.Close)

	res, err := s.Client().Get(s.URL)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	<-done
	if string(body) != "ok" || serverLog.String() != "" { // net/http complains of a write to a hijacked connection
		t.Errorf("%q, server log %q", body, serverLog)
	}
	if !strings.Contains(logged.String(), "where=request") {
		t.Error("not reported")
	}
}

func TestAnAbortedHandlerStaysAborted(t *testing.T) {
	logged := captureLog(t)
	var got any
	func() {
		defer func() { got = recover() }()
		Recoverer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) })).
			ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	}()
	if got != http.ErrAbortHandler {
		t.Error("not raised again:", got)
	}
	if logged.Len() != 0 {
		t.Error("logged:", logged.String())
	}
}
