package api

// Roadmap Phase 165: a request through the port-forward proxy that is still open — an upgraded (WebSocket)
// connection, a stream, a long download, a long poll, an upload — ends with its session and with the registry entry
// it was opened on, not only when the browser or the pod lets go.

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"k8s.io/apimachinery/pkg/util/httpstream"
	"k8s.io/apimachinery/pkg/util/httpstream/spdy"

	"github.com/f1nn17/vinaire/backend/internal/audit"
	"github.com/f1nn17/vinaire/backend/internal/clusters"
	"github.com/f1nn17/vinaire/backend/internal/k8s"
	"github.com/f1nn17/vinaire/backend/internal/safego"
	"github.com/f1nn17/vinaire/backend/internal/stream"
)

// longPodServer is a pod whose answers last: the request path says how.
func longPodServer(w http.ResponseWriter, r *http.Request) bool {
	if !strings.HasSuffix(r.URL.Path, "/portforward") {
		return false
	}
	if _, err := httpstream.Handshake(r, w, []string{"portforward.k8s.io"}); err != nil {
		return true
	}
	conn := spdy.NewResponseUpgrader().UpgradeResponse(w, r, func(s httpstream.Stream, replied <-chan struct{}) error {
		go func() {
			<-replied
			defer func() { _ = s.Close() }()
			if s.Headers().Get("streamType") != "data" {
				return
			}
			br := bufio.NewReader(s)
			req, err := http.ReadRequest(br)
			if err != nil {
				return
			}
			switch req.URL.Path {
			case "/ws": // switches protocols and echoes
				_, _ = io.WriteString(s, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n")
				_, _ = io.Copy(s, br)
			case "/sse": // never ends
				_, _ = io.WriteString(s, "HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\nTransfer-Encoding: chunked\r\n\r\n")
				for {
					if _, err := io.WriteString(s, "8\r\ndata: x\n\r\n"); err != nil {
						return
					}
					time.Sleep(10 * time.Millisecond)
				}
			case "/download": // no length: only the end of the connection says it is complete
				_, _ = io.WriteString(s, "HTTP/1.1 200 OK\r\nConnection: close\r\n\r\n")
				for {
					if _, err := io.WriteString(s, strings.Repeat("d", 1024)); err != nil {
						return
					}
					time.Sleep(10 * time.Millisecond)
				}
			default: // "/poll", "/upload": takes what is sent and never answers
				_, _ = io.Copy(io.Discard, br)
			}
		}()
		return nil
	})
	if conn != nil {
		<-conn.CloseChan()
	}
	return true
}

type proxyRig struct {
	hs   *harness
	addr string
	done chan struct{} // one value for each proxied request whose handler has returned
	pod  string
}

func newProxyRig(t *testing.T, mw ...func(http.Handler) http.Handler) *proxyRig {
	t.Helper()
	t.Cleanup(stream.SetSessionCheckIntervalForTest(20 * time.Millisecond))
	hs := changeHarness(t, nil)
	hs.signIn(t)
	hs.api.handle = longPodServer
	rig := &proxyRig{hs: hs, done: make(chan struct{}, 8), pod: fmt.Sprintf("web-%d", time.Now().UnixNano())}
	router := chi.NewRouter()
	router.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer func() { rig.done <- struct{}{} }()
			next.ServeHTTP(w, r)
		})
	})
	router.Use(mw...)
	router.Use(safego.Recoverer) // the writer the proxy gets in the real router is wrapped, deadlines and all
	router.With(hs.mgr.Middleware).HandleFunc("/proxy/{cluster}/{namespace}/{pod}/{target}/*", hs.h.PortForwardProxy)
	srv := httptest.NewServer(router)
	t.Cleanup(srv.Close)
	rig.addr = srv.Listener.Addr().String()
	return rig
}

// open sends a request over a connection of its own and returns it with a reader past nothing.
func (rig *proxyRig) open(t *testing.T, method, path, headers, body string) (net.Conn, *bufio.Reader) {
	t.Helper()
	c, err := net.Dial("tcp", rig.addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	_ = c.SetDeadline(time.Now().Add(20 * time.Second))
	_, err = fmt.Fprintf(c, "%s /proxy/home/app/%s/8080%s HTTP/1.1\r\nHost: %s\r\nCookie: vinaire_session=sess-viewer\r\n%s\r\n%s",
		method, rig.pod, path, rig.addr, headers, body)
	if err != nil {
		t.Fatal(err)
	}
	return c, bufio.NewReader(c)
}

func (rig *proxyRig) returned(t *testing.T) {
	t.Helper()
	select {
	case <-rig.done:
	case <-time.After(15 * time.Second):
		t.Fatal("the proxy handler is still running")
	}
	for end := time.Now().Add(5 * time.Second); k8s.ActivePortForwardConns.Load() != 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("%d connections into the pod are still open", k8s.ActivePortForwardConns.Load())
		}
	}
}

// ended reads until the connection ends, and fails if it does not.
func ended(t *testing.T, r io.Reader) error {
	t.Helper()
	_, err := io.Copy(io.Discard, r)
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		t.Fatal("the connection outlived what ended it")
	}
	return err
}

func (rig *proxyRig) revoke(*testing.T) { rig.hs.mgr.Sessions.Delete("sess-viewer") }

const wsHeaders = "Connection: Upgrade\r\nUpgrade: websocket\r\n"

func (rig *proxyRig) websocket(t *testing.T) (net.Conn, *bufio.Reader) {
	t.Helper()
	c, br := rig.open(t, "GET", "/ws", wsHeaders, "")
	res, err := http.ReadResponse(br, &http.Request{Method: "GET"})
	if err != nil || res.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("upgrade: %v %+v", err, res)
	}
	echo(t, c, br)
	return c, br
}

func echo(t *testing.T, c net.Conn, br *bufio.Reader) {
	t.Helper()
	if _, err := io.WriteString(c, "ping\n"); err != nil {
		t.Fatal(err)
	}
	if line, err := br.ReadString('\n'); err != nil || line != "ping\n" {
		t.Fatalf("echo: %q %v", line, err)
	}
}

// cutRecord is the record of a connection the proxy ended.
func (rig *proxyRig) cutRecord(t *testing.T, reason string) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		res, err := rig.hs.h.Audit.Query(audit.Filter{}, 20)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range res.Entries {
			if e.Action == "portforward-ended" {
				if e.Name != rig.pod || e.Namespace != "app" || e.Identity != actorName || e.Subject == "" ||
					e.KubernetesUser != actorKubeUser || e.Detail["reason"] != reason || e.Detail["port"] != float64(8080) {
					t.Errorf("record: %+v", e)
				}
				return
			}
		}
	}
	t.Error("the end of the cut connection is not on record")
}

func TestAnUpgradedPortForwardEndsWithItsSession(t *testing.T) {
	rig := newProxyRig(t)
	_, br := rig.websocket(t)
	rig.revoke(t)
	_ = ended(t, br) // the browser sends nothing more, and is still let go
	rig.returned(t)
	rig.cutRecord(t, "session-ended")
}

func TestAnUpgradedPortForwardEndsWithItsCluster(t *testing.T) {
	for reason, change := range map[string]func(*testing.T, *proxyRig){
		"cluster-removed": func(_ *testing.T, rig *proxyRig) { rig.hs.h.Clusters.Remove("home") },
		"cluster-credentials-replaced": func(t *testing.T, rig *proxyRig) {
			e, err := clusters.EntryFromRESTConfig("home", rig.hs.home.RESTConfig, "")
			if err != nil {
				t.Fatal(err)
			}
			rig.hs.h.Clusters.Add(e)
		},
	} {
		t.Run(reason, func(t *testing.T) {
			rig := newProxyRig(t)
			_, br := rig.websocket(t)
			change(t, rig)
			_ = ended(t, br)
			rig.returned(t)
			rig.cutRecord(t, reason)
		})
	}
}

// A response cut in the middle must not look complete.
func TestAStreamingPortForwardResponseEndsWithItsSession(t *testing.T) {
	for _, path := range []string{"/sse", "/download"} {
		t.Run(path, func(t *testing.T) {
			rig := newProxyRig(t)
			_, br := rig.open(t, "GET", path, "", "")
			res, err := http.ReadResponse(br, &http.Request{Method: "GET"})
			if err != nil || res.StatusCode != http.StatusOK {
				t.Fatalf("%v %+v", err, res)
			}
			if _, err := io.ReadFull(res.Body, make([]byte, 64)); err != nil {
				t.Fatal(err)
			}
			rig.revoke(t)
			if err := ended(t, res.Body); err == nil {
				t.Error("the cut response ends as a complete one does")
			}
			rig.returned(t)
			rig.cutRecord(t, "session-ended")
		})
	}
}

// A client that stops reading must not keep the request, its slot and its way into the pod.
func TestAPortForwardDownloadNobodyReadsEndsWithItsSession(t *testing.T) {
	rig := newProxyRig(t)
	rig.open(t, "GET", "/download", "", "")
	time.Sleep(time.Second)
	rig.revoke(t)
	rig.returned(t)
}

func TestAWaitingPortForwardRequestEndsWithItsSession(t *testing.T) {
	for name, req := range map[string]struct{ method, path, headers, body string }{
		"long poll":           {"GET", "/poll", "", ""},
		"upload that stalled": {"PUT", "/upload", "Content-Length: 1000000\r\n", "part"},
	} {
		t.Run(name, func(t *testing.T) {
			rig := newProxyRig(t)
			_, br := rig.open(t, req.method, req.path, req.headers, req.body)
			time.Sleep(300 * time.Millisecond)
			rig.revoke(t)
			res, err := http.ReadResponse(br, &http.Request{Method: req.method})
			if err != nil || res.StatusCode != http.StatusUnauthorized {
				t.Fatalf("%v %+v", err, res)
			}
			if !res.Close {
				t.Error("the connection the cut set deadlines on is offered for another request")
			}
			rig.returned(t)
			rig.cutRecord(t, "session-ended")
		})
	}
}

// A right taken away mid-way ends an open connection (Roadmap Phase 171).
func TestAnUpgradedPortForwardEndsWhenTheRightIsTakenAway(t *testing.T) {
	rig := newProxyRig(t)
	_, br := rig.websocket(t)
	rig.hs.api.mu.Lock()
	rig.hs.api.noForward = map[string]bool{"viewer": true}
	rig.hs.api.mu.Unlock()
	_ = ended(t, br)
	rig.returned(t)
	rig.cutRecord(t, "rights-revoked")
}

// A valid session is left alone, however often it is checked, and nothing is recorded as cut.
func TestAPortForwardOfAValidSessionIsNotCut(t *testing.T) {
	rig := newProxyRig(t)
	c, br := rig.websocket(t)
	time.Sleep(300 * time.Millisecond)
	echo(t, c, br)
	_ = c.Close()
	rig.returned(t)

	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	sc, sbr := rig.open(t, "GET", "/sse", "", "")
	res, err := http.ReadResponse(sbr, &http.Request{Method: "GET"})
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 64)
	for ctx.Err() == nil {
		if _, err := io.ReadFull(res.Body, buf); err != nil {
			t.Fatalf("a valid stream broke: %v", err)
		}
	}
	_ = sc.Close()
	rig.returned(t)
	for _, e := range rig.hs.records(t) {
		if e.Action == "portforward-ended" {
			t.Errorf("recorded as cut: %+v", e)
		}
	}
}
