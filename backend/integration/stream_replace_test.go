// Roadmap Phase 122 (audits VNR-16 / VAI-07): an open log stream into a REAL cluster ends when the registry
// entry it was opened on is replaced or removed - and a stream into another entry does not. The unit tests
// prove the guard's logic; this proves it against a live Kubernetes log stream, and records how long it took.
// Needs a cluster in the current kubeconfig and kubectl; skipped without them. It runs the stream handler
// in-process (AUTH_MODE disabled semantics), so it needs no backend running.
//
//go:build integration

package integration

import (
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/gorilla/websocket"

	"github.com/f1nn17/vinaire/backend/internal/authn"
	"github.com/f1nn17/vinaire/backend/internal/clusters"
	"github.com/f1nn17/vinaire/backend/internal/k8s"
	"github.com/f1nn17/vinaire/backend/internal/originrule"
	"github.com/f1nn17/vinaire/backend/internal/stream"
)

const streamNS = "stream-replace-it"

func liveEntry(t *testing.T, name string) *clusters.Entry {
	t.Helper()
	cs, cfg, err := k8s.NewClientset("")
	if err != nil {
		t.Skipf("no cluster: %v", err)
	}
	return &clusters.Entry{Name: name, Clientset: cs, RESTConfig: cfg}
}

// logsServer serves the real log handler over a registry and returns a dialer for one cluster.
func logsServer(t *testing.T, reg *clusters.Registry) func(cluster string) *websocket.Conn {
	t.Helper()
	auth := &authn.Manager{Mode: authn.ModeDisabled}
	r := chi.NewRouter()
	r.Get("/ws/logs/{namespace}/{name}", stream.ServeLogs(reg, auth, originrule.Rule{}, nil))
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	return func(cluster string) *websocket.Conn {
		u := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws/logs/" + streamNS + "/chatty?cluster=" + cluster
		c, resp, err := websocket.DefaultDialer.Dial(u, http.Header{})
		if err != nil {
			t.Fatalf("dial %s: %v (%v)", cluster, err, resp)
		}
		t.Cleanup(func() { _ = c.Close() })
		return c
	}
}

// firstLine proves the stream is real: a line from the pod arrives.
func firstLine(t *testing.T, c *websocket.Conn) {
	t.Helper()
	_ = c.SetReadDeadline(time.Now().Add(60 * time.Second))
	if _, _, err := c.ReadMessage(); err != nil {
		t.Fatalf("no log line from the pod: %v", err)
	}
}

// closedWithin waits for the connection to end and returns how long it took.
func closedWithin(t *testing.T, c *websocket.Conn, limit time.Duration, since time.Time) time.Duration {
	t.Helper()
	_ = c.SetReadDeadline(time.Now().Add(limit))
	for {
		if _, _, err := c.ReadMessage(); err != nil {
			if ne, ok := err.(interface{ Timeout() bool }); ok && ne.Timeout() {
				t.Fatalf("the stream was still open %s after the change", limit)
			}
			return time.Since(since)
		}
	}
}

// chattyPod starts the pod both tests stream from (a fresh namespace each time).
func chattyPod(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("kubectl"); err != nil {
		t.Skip("kubectl is not installed")
	}
	kubectl(t, "", "delete", "namespace", streamNS, "--ignore-not-found", "--wait=true") // a leftover of an earlier run
	kubectl(t, "", "create", "namespace", streamNS)
	t.Cleanup(func() { _ = exec.Command("kubectl", "delete", "namespace", streamNS, "--wait=false").Run() })
	kubectl(t, "", "-n", streamNS, "run", "chatty", "--image=busybox", "--image-pull-policy=IfNotPresent", "--restart=Never", "--",
		"sh", "-c", "while true; do echo tick; sleep 1; done")
	kubectl(t, "", "-n", streamNS, "wait", "--for=condition=Ready", "pod/chatty", "--timeout=180s")
}

func TestAnOpenLogStreamEndsWhenItsClusterEntryIsReplacedOrRemoved(t *testing.T) {
	chattyPod(t)

	reg := clusters.NewRegistry()
	reg.AddDynamic(liveEntry(t, "primary"))
	reg.AddDynamic(liveEntry(t, "bystander")) // the same cluster registered under another name: untouched by the change
	dial := logsServer(t, reg)

	// 1. credentials replaced: ReconcileClusters removes the entry and adds a rebuilt one under the same name
	victim, bystander := dial("primary"), dial("bystander")
	firstLine(t, victim)
	firstLine(t, bystander)
	changed := time.Now()
	reg.Remove("primary")
	reg.AddDynamic(liveEntry(t, "primary"))
	took := closedWithin(t, victim, 30*time.Second, changed)
	t.Logf("replaced entry: the live log stream ended after %s (guard interval 10s)", took.Round(100*time.Millisecond))
	if took > 20*time.Second {
		t.Fatalf("ending took %s, more than two guard intervals", took)
	}

	// the stream into the other entry is still alive
	_ = bystander.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, _, err := bystander.ReadMessage(); err != nil {
		t.Fatalf("the stream into an untouched entry was closed: %v", err)
	}

	// 2. the cluster removed outright
	again := dial("primary")
	firstLine(t, again)
	removed := time.Now()
	reg.Remove("primary")
	took = closedWithin(t, again, 30*time.Second, removed)
	t.Logf("removed entry: the live log stream ended after %s", took.Round(100*time.Millisecond))

	// 3. a new stream on a name that does not exist is refused, not opened on a stale entry
	if _, resp, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(httptestURL(t, reg), "http")+"/ws/logs/"+streamNS+"/chatty?cluster=primary", nil); err == nil {
		t.Fatal("a stream was opened into a removed cluster")
	} else if resp != nil && resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status %d", resp.StatusCode)
	}
}

func httptestURL(t *testing.T, reg *clusters.Registry) string {
	t.Helper()
	r := chi.NewRouter()
	r.Get("/ws/logs/{namespace}/{name}", stream.ServeLogs(reg, &authn.Manager{Mode: authn.ModeDisabled}, originrule.Rule{}, nil))
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	return srv.URL
}

// The terminal shares the guard; this proves it on a live shell: a command typed into a real exec session runs,
// and when the entry is replaced the session is closed and says why.
func TestAnOpenTerminalEndsWhenItsClusterEntryIsReplaced(t *testing.T) {
	chattyPod(t)
	reg := clusters.NewRegistry()
	reg.AddDynamic(liveEntry(t, "primary"))
	r := chi.NewRouter()
	r.Get("/ws/exec/{namespace}/{name}", stream.ServeExec(reg, &authn.Manager{Mode: authn.ModeDisabled}, originrule.Rule{}, nil))
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	u := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws/exec/" + streamNS + "/chatty?cluster=primary"
	c, resp, err := websocket.DefaultDialer.Dial(u, http.Header{})
	if err != nil {
		t.Fatalf("dial: %v (%v)", err, resp)
	}
	defer c.Close()

	if err := c.WriteJSON(map[string]string{"type": "stdin", "data": "echo marker-$((6*7))\n"}); err != nil {
		t.Fatal(err)
	}
	var seen strings.Builder
	read := func(until string, limit time.Duration) bool {
		_ = c.SetReadDeadline(time.Now().Add(limit))
		for !strings.Contains(seen.String(), until) {
			_, data, err := c.ReadMessage()
			if err != nil {
				return false
			}
			seen.Write(data)
		}
		return true
	}
	if !read("marker-42", 60*time.Second) {
		t.Fatalf("the shell never answered; got %q", seen.String())
	}

	changed := time.Now()
	reg.Remove("primary")
	reg.AddDynamic(liveEntry(t, "primary"))
	if !read("[session closed: cluster-credentials-replaced]", 30*time.Second) {
		t.Fatalf("the terminal was not closed with the reason; got %q", seen.String())
	}
	t.Logf("replaced entry: the live terminal was closed after %s", time.Since(changed).Round(100*time.Millisecond))
}
