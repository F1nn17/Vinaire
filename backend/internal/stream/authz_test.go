package stream

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"

	"github.com/f1nn17/vinaire/backend/internal/authn"
	"github.com/f1nn17/vinaire/backend/internal/clusters"
	"github.com/f1nn17/vinaire/backend/internal/originrule"
	"github.com/f1nn17/vinaire/backend/internal/rows"
)

func podEvent(ns, name string) Event {
	return Event{Type: "modified", Kind: "pods", Row: rows.WorkloadRow{Name: name, Namespace: ns}}
}

func TestEventAuthorizerFailsClosedAndCaches(t *testing.T) {
	var calls atomic.Int32
	failing := false
	a := newEventAuthorizer(func(_ context.Context, group, resource, ns string) (bool, error) {
		calls.Add(1)
		if failing {
			return false, errors.New("api down")
		}
		return resource == "pods" && ns == "team-a", nil
	})
	now := time.Now()
	a.now = func() time.Time { return now }
	ctx := context.Background()

	if !a.allow(ctx, podEvent("team-a", "p1")) {
		t.Error("an allowed namespace was dropped")
	}
	if a.allow(ctx, podEvent("team-b", "p1")) {
		t.Error("a namespace the user can't list was sent")
	}
	for range 50 {
		a.allow(ctx, podEvent("team-a", "again"))
		a.allow(ctx, podEvent("team-b", "again"))
	}
	if calls.Load() != 3 {
		t.Errorf("%d access checks for two namespaces and the cluster-wide question — answers aren't cached", calls.Load())
	}

	// the answer expires, so a revoked permission takes effect within seconds
	now = now.Add(authzCacheTTL + time.Second)
	a.allow(ctx, podEvent("team-a", "p1"))
	if calls.Load() != 5 {
		t.Errorf("an expired answer wasn't re-checked (%d calls)", calls.Load())
	}

	// unknown kinds and unknown row shapes are refused, not guessed
	if a.allow(ctx, Event{Kind: "secrets", Row: rows.WorkloadRow{Namespace: "team-a"}}) {
		t.Error("an unknown kind was allowed")
	}
	if a.allow(ctx, Event{Kind: "pods", Row: "not a row"}) {
		t.Error("an unknown row shape was allowed")
	}

	// when the check itself fails the event is dropped, and the failure isn't cached
	failing = true
	if a.allow(ctx, podEvent("team-c", "p")) {
		t.Error("an event was sent although the access check failed")
	}
	failing = false
	if a.allow(ctx, podEvent("team-c", "p")) {
		t.Error("team-c isn't granted")
	}
	if calls.Load() != 7 {
		t.Error("a failed check was cached")
	}
}

// fakeAPIServer answers SelfSubjectAccessReviews: the token "scoped" may list pods in
// team-a only; "admin" may list everything.
func fakeAPIServer(t *testing.T, asked *atomic.Int32) *httptest.Server {
	t.Helper()
	var mu sync.Mutex
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if !strings.HasSuffix(r.URL.Path, "/selfsubjectaccessreviews") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		asked.Add(1)
		body, _ := io.ReadAll(r.Body)
		var review struct {
			Spec struct {
				ResourceAttributes struct{ Namespace, Verb, Resource string } `json:"resourceAttributes"`
			} `json:"spec"`
		}
		_ = json.Unmarshal(body, &review)
		ra := review.Spec.ResourceAttributes
		token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		allowed := token == "admin" || (token == "scoped" && ra.Verb == "list" && ra.Resource == "pods" && ra.Namespace == "team-a")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"kind": "SelfSubjectAccessReview", "apiVersion": "authorization.k8s.io/v1",
			"status": map[string]any{"allowed": allowed},
		})
	}))
	t.Cleanup(srv.Close)
	return srv
}

// readEvents reads events until want of them have come (at most within) and then for as long as more keep coming
// with less than 300ms between them, so that one too many is seen. A read that times out breaks a gorilla
// connection for good: the short deadline is set only once nothing is awaited any more.
func readEvents(t *testing.T, c *websocket.Conn, want int, within time.Duration) []Event {
	t.Helper()
	var got []Event
	deadline := time.Now().Add(within)
	for {
		if len(got) >= want {
			deadline = time.Now().Add(300 * time.Millisecond)
		}
		_ = c.SetReadDeadline(deadline)
		var e Event
		if err := c.ReadJSON(&e); err != nil {
			return got
		}
		got = append(got, e)
	}
}

// The Definition of Done for this item: a token that may only read pods in one
// namespace sees only that namespace through the live stream, even though the
// informers (and so the hub) carry the whole cluster.
func TestStreamIsScopedToWhatTheCallerMayList(t *testing.T) {
	var asked atomic.Int32
	fake := fakeAPIServer(t, &asked)
	cfg := &rest.Config{Host: fake.URL, BearerToken: "backend-token", TLSClientConfig: rest.TLSClientConfig{Insecure: true}}
	cfg.ContentType = "application/json"
	entry, err := clusters.EntryFromRESTConfig("home", cfg, "")
	if err != nil {
		t.Fatal(err)
	}
	reg := clusters.NewRegistry()
	reg.Add(entry)
	mgr, err := authn.NewManager(context.Background(), authn.ManagerConfig{AuthMode: "token"})
	if err != nil {
		t.Fatal(err)
	}
	for _, tok := range []string{"scoped", "admin"} {
		_ = mgr.Sessions.Create(&authn.Session{ID: "s-" + tok, K8sToken: tok, ExpiresAt: time.Now().Add(time.Hour)})
	}
	hub := NewHub()
	hubs := NewHubRegistry()
	hubs.Set("home", hub)
	srv := httptest.NewServer(ServeWS(hubs, reg, "home", originrule.Rule{}, mgr))
	defer srv.Close()

	dial := func(token string) *websocket.Conn {
		h := http.Header{}
		if token != "" {
			h.Add("Cookie", "vinaire_session=s-"+token)
		}
		c, resp, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), h)
		if err != nil {
			if token == "" && resp != nil && resp.StatusCode == http.StatusUnauthorized {
				return nil
			}
			t.Fatalf("dial as %q: %v", token, err)
		}
		t.Cleanup(func() { c.Close() })
		return c
	}
	if dial("") != nil {
		t.Error("an unauthenticated WebSocket was accepted")
	}
	scoped, admin := dial("scoped"), dial("admin")
	// the upgrade answers the browser before the handler subscribes
	for start := time.Now(); subscribers(hub) < 2; time.Sleep(10 * time.Millisecond) {
		if time.Since(start) > 10*time.Second {
			t.Fatal("the two streams never subscribed")
		}
	}

	hub.Broadcast(podEvent("team-b", "secret-pod"))
	hub.Broadcast(Event{Type: "added", Kind: "deployments", Row: workloadRow("team-a", "dep")})
	hub.Broadcast(Event{Type: "added", Kind: "nodes", Row: nodeRowFor("node-1")})
	hub.Broadcast(podEvent("team-a", "visible-pod"))

	got := readEvents(t, scoped, 1, 10*time.Second)
	if len(got) != 1 || got[0].Kind != "pods" {
		t.Fatalf("the scoped user received %+v, want exactly the team-a pod", got)
	}
	if row, _ := json.Marshal(got[0].Row); !strings.Contains(string(row), "visible-pod") {
		t.Errorf("wrong event: %s", row)
	}

	all := readEvents(t, admin, 4, 10*time.Second)
	if len(all) != 4 {
		t.Errorf("the admin should receive all 4 events, got %d", len(all))
	}
	if asked.Load() == 0 {
		t.Error("the cluster was never asked")
	}
}

func subscribers(h *Hub) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.clients)
}

func workloadRow(ns, name string) rows.WorkloadRow {
	return rows.WorkloadRow{Name: name, Namespace: ns}
}

func nodeRowFor(name string) rows.NodeRow { return rows.NodeRow{Name: name} }

// An open live-update socket ends when its session is ended (sign-out, revoke) and a session signed in to another
// cluster is not given a stream of this one.
func TestStreamEndsWithTheSessionAndIsBoundToItsCluster(t *testing.T) {
	defer setSessionCheckInterval(20 * time.Millisecond)()

	var asked atomic.Int32
	fake := fakeAPIServer(t, &asked)
	cfg := &rest.Config{Host: fake.URL, BearerToken: "backend-token", TLSClientConfig: rest.TLSClientConfig{Insecure: true}}
	cfg.ContentType = "application/json"
	entry, err := clusters.EntryFromRESTConfig("home", cfg, "")
	if err != nil {
		t.Fatal(err)
	}
	reg := clusters.NewRegistry()
	reg.Add(entry)
	mgr, err := authn.NewManager(context.Background(), authn.ManagerConfig{AuthMode: "token"})
	if err != nil {
		t.Fatal(err)
	}
	_ = mgr.Sessions.Create(&authn.Session{ID: "s-live", K8sToken: "admin", Cluster: "home", ExpiresAt: time.Now().Add(time.Hour)})
	_ = mgr.Sessions.Create(&authn.Session{ID: "s-elsewhere", K8sToken: "admin", Cluster: "other", ExpiresAt: time.Now().Add(time.Hour)})
	hubs := NewHubRegistry()
	hubs.Set("home", NewHub())
	srv := httptest.NewServer(ServeWS(hubs, reg, "home", originrule.Rule{}, mgr))
	defer srv.Close()
	url := "ws" + strings.TrimPrefix(srv.URL, "http")

	h := http.Header{}
	h.Add("Cookie", "vinaire_session=s-elsewhere")
	if c, _, err := websocket.DefaultDialer.Dial(url, h); err == nil {
		c.Close()
		t.Fatal("a session signed in to another cluster got a stream of this one")
	}

	h = http.Header{}
	h.Add("Cookie", "vinaire_session=s-live")
	c, _, err := websocket.DefaultDialer.Dial(url, h)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	time.Sleep(100 * time.Millisecond)
	mgr.Sessions.Delete("s-live") // sign-out / revoke
	_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, _, err := c.ReadMessage(); err == nil {
		t.Fatal("unexpected message")
	} else if ne, ok := err.(interface{ Timeout() bool }); ok && ne.Timeout() {
		t.Fatal("the socket stayed open after its session ended")
	}
}

// Someone who may list a kind cluster-wide is asked about once per kind, however many namespaces events come from.
func TestAClusterWideRightIsAskedForOnce(t *testing.T) {
	var calls atomic.Int32
	a := newEventAuthorizer(func(_ context.Context, _, _, ns string) (bool, error) {
		calls.Add(1)
		return ns == "", nil
	})
	for i := range 200 {
		if !a.allow(context.Background(), podEvent(fmt.Sprintf("ns-%d", i), "p")) {
			t.Fatal("dropped")
		}
	}
	if calls.Load() != 1 {
		t.Errorf("%d access checks for 200 namespaces", calls.Load())
	}
}

func TestAResyncIsNotAChange(t *testing.T) {
	pod := func(rv string) *corev1.Pod { return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{ResourceVersion: rv}} }
	if !unchanged(pod("7"), pod("7")) || unchanged(pod("7"), pod("8")) || unchanged(pod(""), pod("")) {
		t.Error("only an update with the same resourceVersion is a resync")
	}
}
