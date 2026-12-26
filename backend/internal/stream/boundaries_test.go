package stream

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/gorilla/websocket"
	"golang.org/x/crypto/ssh"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/remotecommand"

	auditlog "github.com/f1nn17/vinaire/backend/internal/audit"
	"github.com/f1nn17/vinaire/backend/internal/authn"
	"github.com/f1nn17/vinaire/backend/internal/clusters"
	"github.com/f1nn17/vinaire/backend/internal/originrule"
	"github.com/f1nn17/vinaire/backend/internal/provision"
	"github.com/f1nn17/vinaire/backend/internal/safego"
)

// socketPair is a WebSocket and its other end.
func socketPair(t *testing.T) (server, client *websocket.Conn) {
	t.Helper()
	got := make(chan *websocket.Conn, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err == nil {
			got <- c
		}
	}))
	t.Cleanup(srv.Close)
	client, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	server = <-got
	t.Cleanup(func() { _ = client.Close(); _ = server.Close() })
	return server, client
}

func TestEveryKeystrokeIsPassedOnUntilTheClientLeaves(t *testing.T) {
	server, client := socketPair(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stdin := make(chan []byte, 8)
	go readClientMessages(ctx, cancel, server, stdin, make(chan remotecommand.TerminalSize, 1), func() {})
	for _, m := range []string{`{"type":"stdin","data":"a"}`, `not json`, `{"type":"stdin","data":"b"}`} {
		if err := client.WriteMessage(websocket.TextMessage, []byte(m)); err != nil {
			t.Fatal(err)
		}
	}
	for _, want := range []string{"a", "b"} {
		select {
		case got := <-stdin:
			if string(got) != want {
				t.Fatalf("got %q, want %q", got, want)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("%q never arrived", want)
		}
	}
}

func TestTheSocketWriterSaysWhenItCouldNotWrite(t *testing.T) {
	server, _ := socketPair(t)
	w := &wsWriter{conn: server}
	if n, err := w.Write([]byte("hello")); n != 5 || err != nil {
		t.Errorf("%d, %v", n, err)
	}
	_ = server.Close()
	if n, err := w.Write([]byte("hello")); n != 0 || err == nil {
		t.Errorf("a write to a closed socket: %d, %v", n, err)
	}
}

func TestACachedAnswerIsAskedAgainWhenItsTimeIsUp(t *testing.T) {
	calls := 0
	a := newEventAuthorizer(func(context.Context, string, string, string) (bool, error) { calls++; return true, nil })
	now := time.Now()
	a.now = func() time.Time { return now }
	ref := resourceRef{resource: "pods"}
	_, _ = a.may(context.Background(), ref, "Pod", "")
	now = now.Add(authzCacheTTL - time.Nanosecond)
	_, _ = a.may(context.Background(), ref, "Pod", "")
	if calls != 1 {
		t.Fatalf("asked %d times within the answer's lifetime", calls)
	}
	now = now.Add(time.Nanosecond)
	_, _ = a.may(context.Background(), ref, "Pod", "")
	if calls != 2 {
		t.Errorf("asked %d times once it had expired", calls)
	}
}

func TestAClusterWithoutAClientIsRefused(t *testing.T) {
	mgr, err := authn.NewManager(context.Background(), authn.ManagerConfig{AuthMode: "token"})
	if err != nil {
		t.Fatal(err)
	}
	reg := clusters.NewRegistry()
	reg.Add(&clusters.Entry{Name: "hollow"})
	sess := &authn.Session{K8sToken: "t", Cluster: "hollow"}
	if _, err := clientsetFor(reg, mgr, sess, "hollow"); err == nil || !strings.Contains(err.Error(), "unavailable") {
		t.Errorf("clientset: %v", err)
	}
	if _, _, err := restConfigFor(reg, mgr, sess, "hollow"); err == nil || !strings.Contains(err.Error(), "unavailable") {
		t.Errorf("rest config: %v", err)
	}
}

func TestTheFirstContainerIsTheDefault(t *testing.T) {
	asked := 0
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"kind":"Pod","apiVersion":"v1","spec":{"containers":[{"name":"first"},{"name":"second"}]}}`))
	}))
	defer srv.Close()
	cs, err := kubernetes.NewForConfig(&rest.Config{Host: srv.URL, TLSClientConfig: rest.TLSClientConfig{Insecure: true}})
	if err != nil {
		t.Fatal(err)
	}
	if got := resolveContainer(context.Background(), cs, "ns", "p", "second"); got != "second" || asked != 0 {
		t.Errorf("a named container: %q after %d calls", got, asked)
	}
	if got := resolveContainer(context.Background(), cs, "ns", "p", ""); got != "first" {
		t.Errorf("the default: %q", got)
	}
	empty := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"kind":"Pod","apiVersion":"v1","spec":{}}`))
	}))
	defer empty.Close()
	cs, err = kubernetes.NewForConfig(&rest.Config{Host: empty.URL, TLSClientConfig: rest.TLSClientConfig{Insecure: true}})
	if err != nil {
		t.Fatal(err)
	}
	if got := resolveContainer(context.Background(), cs, "ns", "p", ""); got != "" {
		t.Errorf("a pod with no containers: %q", got)
	}
}

// A terminal that is closed because its session ended says so: to the person, and in the audit record. The cluster
// here has taken the upgrade request and not answered it, which client-go waits out whatever its context says: the
// person must be told all the same, not when (or if) the cluster answers.
func TestARevokedTerminalIsAuditedWithWhy(t *testing.T) {
	defer setSessionCheckInterval(20 * time.Millisecond)()
	asked, answer := make(chan struct{}), make(chan struct{})
	var once sync.Once
	api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		once.Do(func() { close(asked) })
		<-answer // not before the test is over
		w.WriteHeader(http.StatusForbidden)
	}))
	t.Cleanup(api.Close)
	t.Cleanup(func() { close(answer) }) // runs first: Close waits for the handler
	entry, err := clusters.EntryFromRESTConfig("home", &rest.Config{Host: api.URL, TLSClientConfig: rest.TLSClientConfig{Insecure: true}}, "")
	if err != nil {
		t.Fatal(err)
	}
	reg := clusters.NewRegistry()
	reg.Add(entry)
	mgr, err := authn.NewManager(context.Background(), authn.ManagerConfig{AuthMode: "token"})
	if err != nil {
		t.Fatal(err)
	}
	if err := mgr.Sessions.Create(&authn.Session{ID: "s", K8sToken: "p", Username: "alice", KubernetesUser: "alice@k8s", Cluster: "home", ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	records := &auditRecords{list: map[string]map[string]any{}}
	r := chi.NewRouter()
	r.Get("/exec/{namespace}/{name}", ServeExec(reg, mgr, originrule.Rule{}, func(action, _, _ string, detail map[string]any) {
		records.mu.Lock()
		defer records.mu.Unlock()
		records.list[action] = detail
	}))
	ui := httptest.NewServer(r)
	t.Cleanup(ui.Close)
	h := http.Header{"Cookie": {"vinaire_session=s"}}
	c, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(ui.URL, "http")+"/exec/ns/p?container=c", h)
	if err != nil {
		t.Fatal(err)
	}
	if got := records.wait(t, "exec"); got[auditlog.DetailKubernetesUser] != "alice@k8s" {
		t.Errorf("start record: %v", got)
	}
	select { // the terminal is waiting for the cluster's answer
	case <-asked:
	case <-time.After(10 * time.Second):
		t.Fatal("the cluster was never asked")
	}
	mgr.Sessions.Delete("s")
	got := strings.Join(readAll(t, c), "\n")
	if !strings.Contains(got, "session closed: "+ReasonSessionEnded) {
		t.Errorf("the person is told %q", got)
	}
	if end := records.wait(t, "exec-ended"); end["closed_by"] != ReasonSessionEnded {
		t.Errorf("end record: %v", end)
	}
}

// What a stream left behind by untilDone still produces does not follow the closing words.
func TestNothingFollowsTheClosingWordsOfATerminal(t *testing.T) {
	wrote := make(chan error, 1)
	ui := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		out := &wsWriter{conn: conn}
		_ = out.writeLast("closed")
		_, err = out.Write([]byte("late output"))
		wrote <- err
	}))
	t.Cleanup(ui.Close)
	c, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(ui.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(readAll(t, c), "\n"); got != "closed" {
		t.Errorf("the person received %q", got)
	}
	if err := <-wrote; !errors.Is(err, errWriterDone) {
		t.Errorf("the late write: %v", err)
	}
}

// The terminal's stream runs on a goroutine of its own: a panic there is recovered and reported as a failure.
func TestAPanicInTheTerminalStreamIsAFailure(t *testing.T) {
	if err := untilDone(context.Background(), func() error { panic("x") }); !errors.Is(err, safego.ErrPanicked) {
		t.Errorf("got %v", err)
	}
}

func TestTheGuardLooksOftenEnoughForItsLimits(t *testing.T) {
	ended := func(t *testing.T, check func() string, idle, max time.Duration) string {
		t.Helper()
		ctx, g := newGuardReason(context.Background(), check, idle, max)
		defer g.cancel()
		select {
		case <-ctx.Done():
			return g.Reason()
		case <-time.After(3 * time.Second):
			return "still open"
		}
	}
	gone := func() string { return ReasonSessionEnded }
	t.Run("a short limit shortens the interval", func(t *testing.T) {
		defer setSessionCheckInterval(time.Hour)()
		if got := ended(t, nil, 200*time.Millisecond, 0); got != ReasonIdle {
			t.Errorf("idle: %s", got)
		}
		if got := ended(t, nil, 0, 200*time.Millisecond); got != ReasonMaxLifetime {
			t.Errorf("lifetime: %s", got)
		}
		// the limit is looked at several times within its own length, not once after it
		started := time.Now()
		ended(t, nil, 0, time.Second)
		if d := time.Since(started); d > 1700*time.Millisecond {
			t.Errorf("a limit of 1s closed after %s", d)
		}
	})
	t.Run("a limit a little over the interval still shortens it", func(t *testing.T) {
		defer setSessionCheckInterval(2 * time.Second)()
		started := time.Now()
		ended(t, nil, time.Second, 0)
		if d := time.Since(started); d > 1700*time.Millisecond {
			t.Errorf("a limit of 1s closed after %s", d)
		}
	})
	t.Run("a long limit does not stretch it", func(t *testing.T) {
		defer setSessionCheckInterval(20 * time.Millisecond)()
		if got := ended(t, gone, time.Hour, time.Hour); got != ReasonSessionEnded {
			t.Errorf("session: %s", got)
		}
	})
	t.Run("a limit too short to divide is not used as an interval", func(t *testing.T) {
		defer setSessionCheckInterval(20 * time.Millisecond)()
		if got := ended(t, nil, 2*time.Nanosecond, 0); got != ReasonIdle {
			t.Errorf("tiny limit: %s", got)
		}
	})
}

func TestAStreamWithoutARegistryOrEntryFollowsTheSessionOnly(t *testing.T) {
	mgr, err := authn.NewManager(context.Background(), authn.ManagerConfig{AuthMode: "token"})
	if err != nil {
		t.Fatal(err)
	}
	sess := &authn.Session{ID: "s", K8sToken: "t", ExpiresAt: time.Now().Add(time.Hour)}
	if err := mgr.Sessions.Create(sess); err != nil {
		t.Fatal(err)
	}
	for what, check := range map[string]func() string{
		"no registry": streamCheck(mgr, sess, nil, "home", &clusters.Entry{}),
		"no entry":    streamCheck(mgr, sess, clusters.NewRegistry(), "home", nil),
	} {
		if got := check(); got != "" {
			t.Errorf("%s: %q", what, got)
		}
	}
}

func TestASubscriberWhoLeavesIsNoLongerCounted(t *testing.T) {
	before := Stats().Clients
	hub := NewHub()
	sub := hub.subscribe()
	if got := Stats().Clients; got != before+1 {
		t.Errorf("subscribed: %d, was %d", got, before)
	}
	hub.unsubscribe(sub)
	if got := Stats().Clients; got != before {
		t.Errorf("left: %d, was %d", got, before)
	}
}

func TestOnlyObjectsWithTheSameVersionAreUnchanged(t *testing.T) {
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{ResourceVersion: "7"}}
	other := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{ResourceVersion: "8"}}
	if unchanged(pod, other) || unchanged(other, pod) {
		t.Error("two versions of an object are a change")
	}
}

func TestIntervalsAreNotNothing(t *testing.T) {
	for what, d := range map[string]time.Duration{
		"informer resync": resyncPeriod, "reload spacing": resyncMinInterval,
		"terminal preparation": nodeTerminalPrepareTimeout, "farewell": nodeTerminalFarewell,
	} {
		if d < time.Second {
			t.Errorf("%s is %s", what, d)
		}
	}
}

func TestALogLineLongerThanTheFirstBufferArrivesWhole(t *testing.T) {
	long := strings.Repeat("y", 200<<10)
	api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(long + "\n"))
	}))
	t.Cleanup(api.Close)
	entry, err := clusters.EntryFromRESTConfig("home", &rest.Config{Host: api.URL, TLSClientConfig: rest.TLSClientConfig{Insecure: true}}, "")
	if err != nil {
		t.Fatal(err)
	}
	reg := clusters.NewRegistry()
	reg.Add(entry)
	mgr, err := authn.NewManager(context.Background(), authn.ManagerConfig{AuthMode: "token"})
	if err != nil {
		t.Fatal(err)
	}
	if err := mgr.Sessions.Create(&authn.Session{ID: "s", K8sToken: "p", Cluster: "home", ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	r := chi.NewRouter()
	r.Get("/logs/{namespace}/{name}", ServeLogs(reg, mgr, originrule.Rule{}, nil))
	ui := httptest.NewServer(r)
	t.Cleanup(ui.Close)
	h := http.Header{"Cookie": {"vinaire_session=s"}}
	c, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(ui.URL, "http")+"/logs/ns/p?container=c", h)
	if err != nil {
		t.Fatal(err)
	}
	if got := readAll(t, c); len(got) != 1 || !strings.Contains(got[0], long) {
		t.Errorf("%d lines", len(got))
	}
}

func TestAPersonWithNoTerminalLeftIsForgotten(t *testing.T) {
	release, refused := takeNodeTerminal("someone")
	if refused != "" {
		t.Fatal(refused)
	}
	second, _ := takeNodeTerminal("someone")
	held := func() (int, bool) {
		nodeTerminals.Lock()
		defer nodeTerminals.Unlock()
		n, ok := nodeTerminals.people["someone"]
		return n, ok
	}
	release()
	if n, ok := held(); !ok || n != 1 {
		t.Errorf("one of two released: %d, %v", n, ok)
	}
	second()
	if _, ok := held(); ok {
		t.Error("still listed with no terminal")
	}
}

// sizeSSH accepts anyone and records the terminal sizes it is told after the shell started.
func sizeSSH(t *testing.T) (address, fingerprint string, sizes func() [][2]uint32) {
	t.Helper()
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	host, err := ssh.NewSignerFromKey(private)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &ssh.ServerConfig{PasswordCallback: func(ssh.ConnMetadata, []byte) (*ssh.Permissions, error) { return nil, nil }}
	cfg.AddHostKey(host)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	var mu sync.Mutex
	var seen [][2]uint32
	go func() {
		c, err := l.Accept()
		if err != nil {
			return
		}
		_, channels, requests, err := ssh.NewServerConn(c, cfg)
		if err != nil {
			return
		}
		go ssh.DiscardRequests(requests)
		for nc := range channels {
			_, reqs, err := nc.Accept()
			if err != nil {
				return
			}
			go func() {
				for r := range reqs {
					if r.Type == "window-change" && len(r.Payload) >= 8 {
						mu.Lock()
						seen = append(seen, [2]uint32{binary.BigEndian.Uint32(r.Payload), binary.BigEndian.Uint32(r.Payload[4:])})
						mu.Unlock()
					}
					_ = r.Reply(true, nil)
				}
			}()
		}
	}()
	return l.Addr().String(), ssh.FingerprintSHA256(host.PublicKey()), func() [][2]uint32 {
		mu.Lock()
		defer mu.Unlock()
		return append([][2]uint32(nil), seen...)
	}
}

// A size the browser sends while Vinaire is still connecting reaches the shell; with none sent, none is made up.
func TestASizeSentBeforeTheShellExistsReachesIt(t *testing.T) {
	for _, c := range []struct {
		what  string
		early bool
		want  int
	}{{"sent early", true, 2}, {"never sent", false, 1}} {
		address, fingerprint, sizes := sizeSSH(t)
		var live terminalShell
		if c.early {
			live.resize(100, 40)
		}
		shell, err := provision.OpenShell(context.Background(), address,
			provision.Credentials{Username: "u", Password: "p"}, fingerprint, 80, 24, &strings.Builder{})
		if err != nil {
			t.Fatal(err)
		}
		live.set(shell)
		live.resize(120, 50) // after this one has arrived, anything set() sent has too
		var got [][2]uint32
		for start := time.Now(); time.Since(start) < 5*time.Second; time.Sleep(10 * time.Millisecond) {
			if got = sizes(); len(got) > 0 && got[len(got)-1] == [2]uint32{120, 50} {
				break
			}
		}
		live.close()
		if len(got) != c.want || (c.early && got[0] != [2]uint32{100, 40}) {
			t.Errorf("%s: %v", c.what, got)
		}
	}
}
