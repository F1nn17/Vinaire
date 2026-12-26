package api

// Roadmap Phase 167: what the port-forward proxy does not let a pod's answer do — switch protocols when nobody
// asked (the connection into the pod stayed open), and say that another origin may read it with the user's cookie.

import (
	"bufio"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/cors"
	"k8s.io/apimachinery/pkg/util/httpstream"
	"k8s.io/apimachinery/pkg/util/httpstream/spdy"
)

// answeringPod writes answer to whatever it is asked, then keeps its side open and reports on closed when the
// proxy hangs up.
func answeringPod(answer string, closed chan<- struct{}) func(http.ResponseWriter, *http.Request) bool {
	return servingPod(func(_ *http.Request, br *bufio.Reader, s io.Writer) {
		if _, err := io.WriteString(s, answer); err != nil {
			return
		}
		_, _ = io.Copy(io.Discard, br)
		closed <- struct{}{}
	})
}

// servingPod is a pod that serve answers: req is what it was asked, br what follows the headers.
func servingPod(serve func(req *http.Request, br *bufio.Reader, s io.Writer)) func(http.ResponseWriter, *http.Request) bool {
	return func(w http.ResponseWriter, r *http.Request) bool {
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
				serve(req, br, s)
			}()
			return nil
		})
		if conn != nil {
			<-conn.CloseChan()
		}
		return true
	}
}

// exchange sends one request to a pod that answers with answer, and returns what the client got.
func exchange(t *testing.T, rig *proxyRig, method, headers, answer string) (*http.Response, string) {
	t.Helper()
	closed := make(chan struct{}, 1)
	rig.hs.api.handle = answeringPod(answer, closed)
	c, br := rig.open(t, method, "/x", headers, "")
	res, err := http.ReadResponse(br, &http.Request{Method: method})
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode < 200 && res.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("an interim answer reached the client: %d %v", res.StatusCode, res.Header)
	}
	var body []byte
	if res.StatusCode != http.StatusSwitchingProtocols {
		if body, err = io.ReadAll(res.Body); err != nil {
			t.Fatal(err)
		}
	}
	_ = c.Close()
	rig.returned(t)
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Error("the pod's side of the connection is still open")
	}
	return res, string(body)
}

func TestAPortForwardRefusesASwitchNobodyAskedFor(t *testing.T) {
	const line = "HTTP/1.1 101 Switching Protocols\r\n"
	for name, c := range map[string]struct{ asked, answer string }{
		"named by the pod":        {answer: line + "Upgrade: websocket\r\nConnection: Upgrade\r\n\r\n"},
		"no protocol at all":      {answer: line + "\r\n"},
		"an empty protocol":       {answer: line + "Upgrade: \r\nConnection: Upgrade\r\n\r\n"},
		"Upgrade and no token":    {answer: line + "Upgrade: websocket\r\n\r\n"},
		"Connection says nothing": {asked: "Upgrade: websocket\r\n", answer: line + "Upgrade: websocket\r\nConnection: Upgrade\r\n\r\n"},
		"a token and no protocol": {asked: "Connection: Upgrade\r\n", answer: line + "Connection: Upgrade\r\n\r\n"},
		"another protocol":        {asked: wsHeaders, answer: line + "Upgrade: h2c\r\nConnection: Upgrade\r\n\r\n"},
		"asked, pod names none":   {asked: wsHeaders, answer: line + "\r\n"},
	} {
		t.Run(name, func(t *testing.T) {
			rig := newProxyRig(t)
			res, _ := exchange(t, rig, "GET", c.asked, c.answer)
			if res.StatusCode != http.StatusBadGateway {
				t.Errorf("status %d, want 502", res.StatusCode)
			}
		})
	}
}

// noCredentials fails on the header in any casing.
func noCredentials(t *testing.T, where string, h http.Header) {
	t.Helper()
	for k, v := range h {
		if len(v) > 0 && strings.EqualFold(k, "Access-Control-Allow-Credentials") { // an announced trailer has no value
			t.Errorf("%s carries %s: %q", where, k, v)
		}
	}
}

const podCORS = "access-control-ALLOW-credentials: true\r\nACCESS-CONTROL-ALLOW-CREDENTIALS: true\r\n" +
	"Access-Control-Allow-Origin: https://evil.example.com\r\nAccess-Control-Expose-Headers: X-App\r\n"

func TestAPortForwardDropsThePodsAllowCredentials(t *testing.T) {
	const ok = "HTTP/1.1 200 OK\r\nConnection: close\r\n"
	for name, c := range map[string]struct{ method, asked, answer string }{
		"a page":       {answer: ok + podCORS + "Content-Length: 2\r\n\r\nhi"},
		"an error":     {answer: "HTTP/1.1 500 Oops\r\n" + podCORS + "Content-Length: 2\r\n\r\nhi"},
		"a preflight":  {method: "OPTIONS", answer: "HTTP/1.1 204 No Content\r\n" + podCORS + "\r\n"},
		"a switch":     {asked: wsHeaders, answer: "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n" + podCORS + "\r\n"},
		"early hints":  {answer: "HTTP/1.1 103 Early Hints\r\n" + podCORS + "\r\n" + ok + podCORS + "Content-Length: 2\r\n\r\nhi"},
		"a trailer":    {answer: ok + podCORS + "Transfer-Encoding: chunked\r\nTrailer: Access-Control-Allow-Credentials\r\n\r\n2\r\nhi\r\n0\r\nAccess-Control-Allow-Credentials: true\r\n\r\n"},
		"a late trail": {answer: ok + podCORS + "Transfer-Encoding: chunked\r\n\r\n2\r\nhi\r\n0\r\naccess-control-allow-credentials: true\r\n\r\n"},
	} {
		t.Run(name, func(t *testing.T) {
			if c.method == "" {
				c.method = "GET"
			}
			rig := newProxyRig(t)
			res, _ := exchange(t, rig, c.method, c.asked, c.answer)
			if res.StatusCode == http.StatusBadGateway {
				t.Fatal("the answer did not come through")
			}
			noCredentials(t, "the answer", res.Header)
			noCredentials(t, "the trailer", res.Trailer)
			// The rest of what the app says about other origins is the app's business.
			if res.Header.Get("Access-Control-Allow-Origin") != "https://evil.example.com" ||
				res.Header.Get("Access-Control-Expose-Headers") != "X-App" {
				t.Errorf("headers: %v", res.Header)
			}
		})
	}
}

// A pod's Clear-Site-Data would sign the person out of Vinaire: it goes, wherever the pod puts it (Roadmap Phase 170).
func TestAPortForwardDropsThePodsClearSiteData(t *testing.T) {
	const ok = "HTTP/1.1 200 OK\r\nConnection: close\r\n"
	const wipe = "clear-SITE-data: \"cookies\"\r\nCLEAR-SITE-DATA: \"*\"\r\nX-App: kept\r\n"
	for name, c := range map[string]struct{ asked, answer string }{
		"a page":       {answer: ok + wipe + "Content-Length: 2\r\n\r\nhi"},
		"an error":     {answer: "HTTP/1.1 500 Oops\r\n" + wipe + "Content-Length: 2\r\n\r\nhi"},
		"a switch":     {asked: wsHeaders, answer: "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n" + wipe + "\r\n"},
		"a trailer":    {answer: ok + wipe + "Transfer-Encoding: chunked\r\nTrailer: Clear-Site-Data\r\n\r\n2\r\nhi\r\n0\r\nClear-Site-Data: \"cookies\"\r\n\r\n"},
		"a late trail": {answer: ok + wipe + "Transfer-Encoding: chunked\r\n\r\n2\r\nhi\r\n0\r\nclear-site-data: \"cookies\"\r\n\r\n"},
	} {
		t.Run(name, func(t *testing.T) {
			rig := newProxyRig(t)
			res, _ := exchange(t, rig, "GET", c.asked, c.answer)
			if res.StatusCode == http.StatusBadGateway {
				t.Fatal("the answer did not come through")
			}
			for where, h := range map[string]http.Header{"the answer": res.Header, "the trailer": res.Trailer} {
				for k, v := range h {
					if len(v) > 0 && strings.EqualFold(k, "Clear-Site-Data") { // an announced trailer has no value
						t.Errorf("%s carries %s: %q", where, k, v)
					}
				}
			}
			if res.Header.Get("X-App") != "kept" {
				t.Errorf("headers: %v", res.Header)
			}
		})
	}
}

// What Vinaire's own CORS middleware says stays, once, whatever the pod says.
func TestAPortForwardKeepsVinairesAllowCredentials(t *testing.T) {
	const origin = "https://ui.example.com"
	own := cors.Handler(cors.Options{AllowedOrigins: []string{origin}, AllowCredentials: true})
	const ok = "HTTP/1.1 200 OK\r\nConnection: close\r\nContent-Length: 2\r\n"
	for name, c := range map[string]struct{ asked, answer string }{
		"the pod says it too":  {answer: ok + "Access-Control-Allow-Credentials: true\r\n\r\nhi"},
		"the pod says nothing": {answer: ok + "\r\nhi"},
		"a switch": {asked: wsHeaders, answer: "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\n" +
			"Connection: Upgrade\r\nAccess-Control-Allow-Credentials: true\r\n\r\n"},
		"a refused switch": {answer: "HTTP/1.1 101 Switching Protocols\r\n\r\n"},
	} {
		t.Run(name, func(t *testing.T) {
			rig := newProxyRig(t, own)
			res, _ := exchange(t, rig, "GET", "Origin: "+origin+"\r\n"+c.asked, c.answer)
			if got := res.Header.Values("Access-Control-Allow-Credentials"); len(got) != 1 || got[0] != "true" {
				t.Errorf("Allow-Credentials: %q", got)
			}
		})
	}
}
