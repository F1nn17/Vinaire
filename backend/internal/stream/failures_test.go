package stream

// What the log and terminal streams refuse, and what a terminal the cluster refuses leaves behind (Roadmap Phase 143).

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/gorilla/websocket"
	"k8s.io/client-go/rest"

	"github.com/f1nn17/vinaire/backend/internal/authn"
	"github.com/f1nn17/vinaire/backend/internal/clusters"
	"github.com/f1nn17/vinaire/backend/internal/originrule"
	"github.com/f1nn17/vinaire/backend/internal/provision"
)

type streamFixture struct {
	mu      sync.Mutex
	calls   []string // "METHOD path auth" of every request the cluster received
	audited []string
	ui      *httptest.Server
	auth    *authn.Manager
}

func newStreamFixture(t *testing.T) *streamFixture {
	t.Helper()
	f := &streamFixture{}
	api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.calls = append(f.calls, r.Method+" "+r.URL.Path+" "+r.Header.Get("Authorization"))
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/pods/plain/log") {
			_, _ = w.Write([]byte("2026-01-02T03:04:05.5Z a WARNing\nno timestamp: fatal\n"))
			return
		}
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"Forbidden","code":403,"message":"the cluster says no"}`))
	}))
	t.Cleanup(api.Close)
	entry, err := clusters.EntryFromRESTConfig("home", &rest.Config{Host: api.URL, BearerToken: "backend", TLSClientConfig: rest.TLSClientConfig{Insecure: true}}, "")
	if err != nil {
		t.Fatal(err)
	}
	reg := clusters.NewRegistry()
	reg.Add(entry)
	mgr, err := authn.NewManager(context.Background(), authn.ManagerConfig{AuthMode: "token"})
	if err != nil {
		t.Fatal(err)
	}
	f.auth = mgr
	for id, cluster := range map[string]string{"mine": "home", "elsewhere": "other"} {
		if err := mgr.Sessions.Create(&authn.Session{ID: id, K8sToken: "person", Username: "alice", Cluster: cluster, ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
			t.Fatal(err)
		}
	}
	r := chi.NewRouter()
	r.Get("/logs/{namespace}/{name}", ServeLogs(reg, mgr, originrule.Rule{}, nil))
	r.Get("/exec/{namespace}/{name}", ServeExec(reg, mgr, originrule.Rule{}, func(action, name, identity string, _ map[string]any) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.audited = append(f.audited, action+" "+name+" "+identity)
	}))
	r.Get("/provision/{id}", ServeProvision(provision.NewRegistry(), mgr, originrule.Rule{}, nil))
	f.ui = httptest.NewServer(r)
	t.Cleanup(f.ui.Close)
	return f
}

func (f *streamFixture) dial(path, session, origin string) (*websocket.Conn, int) {
	h := http.Header{}
	if session != "" {
		h.Set("Cookie", "vinaire_session="+session)
	}
	if origin != "" {
		h.Set("Origin", origin)
	}
	c, resp, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(f.ui.URL, "http")+path, h)
	code := 0
	if resp != nil {
		code = resp.StatusCode
	}
	if err != nil {
		return nil, code
	}
	return c, code
}

func (f *streamFixture) snapshot() (calls, audited []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...), append([]string(nil), f.audited...)
}

func TestAStreamIsRefusedBeforeItOpens(t *testing.T) {
	f := newStreamFixture(t)
	for _, c := range []struct {
		what, path, session string
		want                int
	}{
		{"logs with no session", "/logs/ns/p?container=c", "", 401},
		{"terminal with no session", "/exec/ns/p?container=c", "", 401},
		{"provisioning with no session", "/provision/1", "", 401},
		{"logs of an unknown cluster", "/logs/ns/p?container=c&cluster=nope", "mine", 400},
		{"terminal of an unknown cluster", "/exec/ns/p?container=c&cluster=nope", "mine", 400},
		{"logs with a session of another cluster", "/logs/ns/p?container=c", "elsewhere", 400},
		{"terminal with a session of another cluster", "/exec/ns/p?container=c", "elsewhere", 400},
		{"a provisioning run that is not yours", "/provision/1", "mine", 404},
	} {
		if conn, code := f.dial(c.path, c.session, ""); conn != nil || code != c.want {
			t.Errorf("%s: %d (open: %v), want %d", c.what, code, conn != nil, c.want)
		}
	}
	calls, audited := f.snapshot()
	if len(calls) != 0 || len(audited) != 0 {
		t.Errorf("a refused stream reached the cluster or the audit log: %v %v", calls, audited)
	}
	// a page of another origin may not open either of them
	for _, path := range []string{"/logs/ns/p?container=c", "/exec/ns/p?container=c"} {
		if conn, code := f.dial(path, "mine", "https://evil.example"); conn != nil || code != http.StatusForbidden {
			t.Errorf("%s from another origin: %d", path, code)
		}
	}
	if _, audited := f.snapshot(); len(audited) != 0 {
		t.Errorf("audited: %v", audited)
	}
}

func readAll(t *testing.T, c *websocket.Conn) []string {
	t.Helper()
	defer c.Close()
	var out []string
	_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
	for {
		_, msg, err := c.ReadMessage()
		if err != nil {
			return out
		}
		out = append(out, strings.TrimSpace(string(msg)))
	}
}

func TestATerminalTheClusterRefusesIsStillAuditedAtStartAndEnd(t *testing.T) {
	f := newStreamFixture(t)
	conn, code := f.dial("/exec/ns/p?container=c", "mine", "")
	if conn == nil {
		t.Fatalf("dial: %d", code)
	}
	got := strings.Join(readAll(t, conn), "\n")
	if !strings.Contains(got, "session ended") {
		t.Errorf("the person is not told: %q", got)
	}
	var calls, audited []string
	for i := 0; i < 500; i++ {
		if calls, audited = f.snapshot(); len(audited) == 2 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if strings.Join(audited, ",") != "exec p alice,exec-ended p alice" {
		t.Errorf("audit: %v", audited)
	}
	for _, c := range calls {
		if !strings.HasSuffix(c, "Bearer person") {
			t.Errorf("not the caller's identity: %s", c)
		}
	}
}

func TestLogsSayWhyTheyCannotBeReadAndSplitTheLinesTheyGet(t *testing.T) {
	f := newStreamFixture(t)
	conn, code := f.dial("/logs/ns/secret?container=c", "mine", "")
	if conn == nil {
		t.Fatalf("dial: %d", code)
	}
	if got := readAll(t, conn); len(got) != 1 || !strings.Contains(got[0], `"level":"ERROR"`) {
		t.Errorf("refused logs: %v", got)
	}
	conn, _ = f.dial("/logs/ns/plain?container=c", "mine", "")
	got := readAll(t, conn)
	want := []string{`{"time":"03:04:05","level":"WARN","text":"a WARNing"}`, `{"time":"","level":"ERROR","text":"no timestamp: fatal"}`}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("lines: %v", got)
	}
}
