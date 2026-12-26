package stream

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/gorilla/websocket"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"

	auditlog "github.com/f1nn17/vinaire/backend/internal/audit"
	"github.com/f1nn17/vinaire/backend/internal/authn"
	"github.com/f1nn17/vinaire/backend/internal/clusters"
	"github.com/f1nn17/vinaire/backend/internal/originrule"
)

func signedIn(t *testing.T, s *authn.Session) (*authn.Manager, http.Header) {
	t.Helper()
	mgr, err := authn.NewManager(context.Background(), authn.ManagerConfig{AuthMode: "token"})
	if err != nil {
		t.Fatal(err)
	}
	s.ID, s.ExpiresAt = "s1", time.Now().Add(time.Hour)
	if err := mgr.Sessions.Create(s); err != nil {
		t.Fatal(err)
	}
	return mgr, http.Header{"Cookie": {"vinaire_session=s1"}}
}

func dialWS(t *testing.T, h http.Handler, path string, header http.Header) *websocket.Conn {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	c, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http")+path, header)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	_ = c.SetReadDeadline(time.Now().Add(8 * time.Second))
	return c
}

// A message from the page does not end a stream that only sends.
func TestAMessageFromTheClientDoesNotEndTheLiveStream(t *testing.T) {
	mgr, err := authn.NewManager(context.Background(), authn.ManagerConfig{AuthMode: string(authn.ModeDisabled)})
	if err != nil {
		t.Fatal(err)
	}
	hubs, hub := NewHubRegistry(), NewHub()
	hubs.Set("home", hub)
	before := Stats().Clients
	c := dialWS(t, ServeWS(hubs, clusters.NewRegistry(), "home", originrule.Rule{}, mgr), "/", nil)
	for start := time.Now(); Stats().Clients == before; time.Sleep(5 * time.Millisecond) {
		if time.Since(start) > 5*time.Second {
			t.Fatal("never subscribed")
		}
	}
	if err := c.WriteMessage(websocket.TextMessage, []byte("hello")); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond) // long enough for the message to be read
	hub.Broadcast(Event{Type: "added", Kind: "pods"})
	if _, data, err := c.ReadMessage(); err != nil || !strings.Contains(string(data), `"added"`) {
		t.Errorf("%s, %v", data, err)
	}
}

func TestAMessageFromTheClientDoesNotEndTheLogs(t *testing.T) {
	more := make(chan struct{})
	api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "first\n")
		w.(http.Flusher).Flush()
		select {
		case <-more:
			_, _ = io.WriteString(w, "second\n")
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(api.Close)
	entry, err := clusters.EntryFromRESTConfig("home", &rest.Config{Host: api.URL, TLSClientConfig: rest.TLSClientConfig{Insecure: true}}, "")
	if err != nil {
		t.Fatal(err)
	}
	reg := clusters.NewRegistry()
	reg.Add(entry)
	mgr, header := signedIn(t, &authn.Session{K8sToken: "t", Cluster: "home"})
	r := chi.NewRouter()
	r.Get("/logs/{namespace}/{name}", ServeLogs(reg, mgr, originrule.Rule{}, nil))
	c := dialWS(t, r, "/logs/ns/p?container=c", header)
	read := func(want string) {
		t.Helper()
		if _, data, err := c.ReadMessage(); err != nil || !strings.Contains(string(data), want) {
			t.Fatalf("want %q: %s, %v", want, data, err)
		}
	}
	read("first")
	if err := c.WriteMessage(websocket.TextMessage, []byte("hello")); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	close(more)
	read("second")
}

func TestAnUpdateOfSomethingUnreadableIsAChange(t *testing.T) {
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{ResourceVersion: "7"}}
	if unchanged(pod, "not an object") || unchanged("not an object", pod) || !unchanged(pod, pod.DeepCopy()) {
		t.Error("only two readings of one version are unchanged")
	}
}

// The audit record of a terminal names the person and the Kubernetes user they are.
func TestTheTerminalRecordNamesWhoOpenedIt(t *testing.T) {
	node := newTestSSH(t, false, nil)
	for _, s := range []*authn.Session{
		{K8sToken: "t", Username: "Alice", KubernetesUser: "alice@k8s"},
		{K8sToken: "t"},
	} {
		mgr, header := signedIn(t, s)
		type record struct {
			who    string
			detail map[string]any
		}
		records := make(chan record, 4)
		h := ServeNodeTerminal(nil, mgr, originrule.Rule{}, testGate{target: passwordTarget(node.address, node.fingerprint, "wrong")},
			func(_, _, who string, detail map[string]any) { records <- record{who, detail} })
		c := dialWS(t, h, "/", header)
		if err := c.WriteMessage(websocket.TextMessage, []byte("{}")); err != nil {
			t.Fatal(err)
		}
		select {
		case got := <-records:
			want := s.Username
			if want == "" {
				want = s.OwnerKey()
			}
			user, named := got.detail[auditlog.DetailKubernetesUser]
			if got.who != want || named != (s.KubernetesUser != "") || (named && user != s.KubernetesUser) {
				t.Errorf("who %q (want %q), %v", got.who, want, got.detail)
			}
		case <-time.After(8 * time.Second):
			t.Fatal("nothing was recorded")
		}
	}
}
