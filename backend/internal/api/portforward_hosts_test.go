package api

// Roadmap Phase 170: a forwarded app on a host of its own. The way in (open on the main host, a single-use code posted
// to the app's host, that host's cookie), what the app's host refuses, and what the pod is and is not told.

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"k8s.io/apimachinery/pkg/util/httpstream"
	"k8s.io/apimachinery/pkg/util/httpstream/spdy"

	"github.com/f1nn17/vinaire/backend/internal/forwardhost"
	"github.com/f1nn17/vinaire/backend/internal/stream"
)

const (
	portsDomain = "ports.example.test"
	mainOrigin  = "https://vinaire.example.test"
)

// appPod answers with what it was asked (as JSON) and sets cookies; /ws switches protocols and echoes.
func appPod(w http.ResponseWriter, r *http.Request) bool {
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
			if req.URL.Path == "/ws" {
				_, _ = io.WriteString(s, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n")
				_, _ = io.Copy(s, br)
				return
			}
			if req.URL.Path == "/trailers" {
				_, _ = io.WriteString(s, "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\nTrailer: Clear-Site-Data\r\n\r\n"+
					"2\r\nhi\r\n0\r\nClear-Site-Data: \"cookies\"\r\n\r\n")
				return
			}
			body, _ := json.Marshal(map[string]any{"host": req.Host, "uri": req.RequestURI, "header": req.Header})
			_, _ = fmt.Fprintf(s, "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: %d\r\n"+
				"Set-Cookie: app=1; Path=/; Domain=example.test\r\nSet-Cookie: __Host-vinaire_session=evil; Path=/; Secure\r\n"+
				"Set-Cookie: vinaire_forward=evil\r\nClear-Site-Data: \"cookies\"\r\nAccess-Control-Allow-Credentials: true\r\n"+
				"Location: http://localhost:8080/next\r\n\r\n%s", len(body), body)
		}()
		return nil
	})
	if conn != nil {
		<-conn.CloseChan()
	}
	return true
}

type hostRig struct {
	hs   *harness
	addr string
}

func newHostRig(t *testing.T) *hostRig {
	t.Helper()
	t.Cleanup(stream.SetSessionCheckIntervalForTest(20 * time.Millisecond))
	hs := changeHarness(t, nil)
	hs.signIn(t)
	hs.api.handle = appPod
	d, err := forwardhost.Parse(portsDomain)
	if err != nil {
		t.Fatal(err)
	}
	hs.h.ForwardHosts = d
	hs.mgr.CookieSecure, hs.mgr.HostOnlyCookies = true, true
	main := chi.NewRouter()
	main.With(hs.mgr.Middleware).Post("/api/v1/port-forwards", hs.h.OpenPortForward)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if apps, label := d.Classify(r.Host); apps {
			hs.h.ServePortForwardHost(w, r, label)
			return
		}
		main.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return &hostRig{hs: hs, addr: srv.Listener.Addr().String()}
}

func (rig *hostRig) do(t *testing.T, method, host, path, body string, header map[string]string) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest(method, "http://"+rig.addr+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Host = host
	for k, v := range header {
		req.Header.Set(k, v)
	}
	client := &http.Client{Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	b, _ := io.ReadAll(res.Body)
	return res, string(b)
}

type opened struct{ host, code string }

var opaqueLabel = regexp.MustCompile(`^[a-z2-7]{32}$`)

func (rig *hostRig) open(t *testing.T, pod string) opened {
	t.Helper()
	res, body := rig.do(t, "POST", "vinaire.example.test", "/api/v1/port-forwards",
		`{"namespace":"app","pod":"`+pod+`","port":8080}`,
		map[string]string{"Origin": mainOrigin, "Cookie": "__Host-vinaire_session=sess-viewer", "X-Cluster": "home"})
	var out struct{ URL, Code string }
	if res.StatusCode != 200 || json.Unmarshal([]byte(body), &out) != nil {
		t.Fatalf("open: %d %s", res.StatusCode, body)
	}
	u, err := url.Parse(out.URL)
	if err != nil || u.Scheme != "https" || u.Path != forwardhost.HandoffPath || u.RawQuery != "" || strings.Contains(out.URL, out.Code) {
		t.Fatalf("address: %q", out.URL)
	}
	label, rest, _ := strings.Cut(u.Host, ".")
	// opaque: nothing but the digest. Not "does not contain the pod's name": a random label holds "db" now and then
	if rest != portsDomain || !opaqueLabel.MatchString(label) {
		t.Fatalf("the host says what it is: %q", u.Host)
	}
	return opened{host: u.Host, code: out.Code}
}

func (rig *hostRig) handoff(t *testing.T, host, code, origin string) (*http.Response, *http.Cookie) {
	t.Helper()
	res, _ := rig.do(t, "POST", host, forwardhost.HandoffPath, url.Values{"code": {code}}.Encode(),
		map[string]string{"Origin": origin, "Content-Type": "application/x-www-form-urlencoded", "Sec-Fetch-Site": "cross-site"})
	for _, c := range res.Cookies() {
		if c.Name == forwardhost.CookieName {
			return res, c
		}
	}
	return res, nil
}

func (rig *hostRig) signedIn(t *testing.T, pod string) (string, string) {
	t.Helper()
	o := rig.open(t, pod)
	res, c := rig.handoff(t, o.host, o.code, mainOrigin)
	if res.StatusCode != http.StatusOK || res.Header.Get("Location") != "" || c == nil {
		t.Fatalf("handoff: %d %v", res.StatusCode, res.Header)
	}
	if !c.HttpOnly || !c.Secure || c.Path != "/" || c.Domain != "" || c.SameSite != http.SameSiteLaxMode || c.Value == "sess-viewer" {
		t.Fatalf("cookie: %+v", c)
	}
	return o.host, forwardhost.CookieName + "=" + c.Value
}

func TestAForwardedAppOnItsOwnHost(t *testing.T) {
	rig := newHostRig(t)
	host, cookie := rig.signedIn(t, "web")

	res, body := rig.do(t, "GET", host, "/a%2Fb?q=1", "", map[string]string{
		"Cookie": cookie + "; app=0; __Host-vinaire_session=sess-viewer", "Authorization": "Bearer the-apps-own", "X-Forwarded-Host": "evil.test"})
	if res.StatusCode != 200 {
		t.Fatalf("%d %s", res.StatusCode, body)
	}
	var seen struct {
		Host, URI string
		Header    http.Header
	}
	if err := json.Unmarshal([]byte(body), &seen); err != nil {
		t.Fatal(err)
	}
	if seen.Host != host || seen.URI != "/a%2Fb?q=1" || seen.Header.Get("Cookie") != "app=0" ||
		seen.Header.Get("Authorization") != "Bearer the-apps-own" || seen.Header.Get("X-Forwarded-Host") != host || seen.Header.Get("X-Forwarded-Proto") != "https" {
		t.Errorf("the pod was told %+v", seen)
	}
	if strings.Contains(body, "sess-viewer") || strings.Contains(body, strings.TrimPrefix(cookie, forwardhost.CookieName+"=")) {
		t.Errorf("the pod saw a credential of Vinaire's: %s", body)
	}
	if got := res.Header.Values("Set-Cookie"); len(got) != 1 || got[0] != "app=1; Path=/" {
		t.Errorf("Set-Cookie: %q", got)
	}
	for _, h := range []string{"Clear-Site-Data", "Access-Control-Allow-Credentials", "Content-Security-Policy"} {
		if v := res.Header.Get(h); v != "" {
			t.Errorf("%s: %q", h, v)
		}
	}
	if res.Header.Get("Location") != "/next" {
		t.Errorf("Location: %q", res.Header.Get("Location"))
	}
	trailed, _ := rig.do(t, "GET", host, "/trailers", "", map[string]string{"Cookie": cookie})
	if v := trailed.Trailer.Get("Clear-Site-Data"); trailed.StatusCode != 200 || v != "" {
		t.Errorf("trailers: %d %q", trailed.StatusCode, v)
	}
	rig.hs.assertRecorded(t, "portforward-open", "web")
	rig.hs.assertRecorded(t, "portforward-signin", "web")
	rig.hs.assertRecorded(t, "portforward", "web")
}

func TestACodeIsGoodOnceForItsHostAndOrigin(t *testing.T) {
	rig := newHostRig(t)
	o, other := rig.open(t, "web"), rig.open(t, "db")
	if o.host == other.host {
		t.Fatal("two targets share a host")
	}
	for name, try := range map[string]struct{ host, code, origin string }{
		"another app's host": {other.host, o.code, mainOrigin},
		"another origin":     {o.host, o.code, "https://" + other.host},
		"no origin":          {o.host, o.code, ""},
		"a null origin":      {o.host, o.code, "null"},
		"a wrong code":       {o.host, strings.Repeat("A", 43), mainOrigin},
	} {
		if res, c := rig.handoff(t, try.host, try.code, try.origin); res.StatusCode != http.StatusForbidden || c != nil {
			t.Errorf("%s: %d", name, res.StatusCode)
		}
	}
	// a code in the query is not read, and the handoff is a POST
	if res, _ := rig.do(t, "POST", o.host, forwardhost.HandoffPath+"?code="+o.code, "", map[string]string{"Origin": mainOrigin, "Content-Type": "application/x-www-form-urlencoded"}); res.StatusCode != http.StatusForbidden {
		t.Errorf("code in the URL: %d", res.StatusCode)
	}
	if res, _ := rig.do(t, "GET", o.host, forwardhost.HandoffPath, "", nil); res.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("GET: %d", res.StatusCode)
	}
	if res, c := rig.handoff(t, o.host, o.code, mainOrigin); res.StatusCode != http.StatusOK || c == nil {
		t.Fatalf("the refused attempts spent the code: %d", res.StatusCode)
	}
	if res, c := rig.handoff(t, o.host, o.code, mainOrigin); res.StatusCode != http.StatusForbidden || c != nil {
		t.Errorf("a code was redeemed twice: %d", res.StatusCode)
	}
}

func TestOpeningAForwardedAppNeedsHTTPSAndAValidTarget(t *testing.T) {
	rig := newHostRig(t)
	open := func(origin, cluster, body string) int {
		res, _ := rig.do(t, "POST", "vinaire.example.test", "/api/v1/port-forwards", body,
			map[string]string{"Origin": origin, "Cookie": "__Host-vinaire_session=sess-viewer", "X-Cluster": cluster})
		return res.StatusCode
	}
	good := `{"namespace":"app","pod":"web","port":8080}`
	for name, got := range map[string][2]int{
		"http":      {open("http://vinaire.example.test", "home", good), 400},
		"no origin": {open("", "home", good), 400},
		"cluster":   {open(mainOrigin, "nope", good), 400},
		"pod":       {open(mainOrigin, "home", `{"namespace":"app","pod":"../x","port":8080}`), 400},
		"port":      {open(mainOrigin, "home", `{"namespace":"app","pod":"web","port":70000}`), 400},
		"a second name": {func() int {
			res, _ := rig.do(t, "POST", "vinaire.example.test", "/api/v1/port-forwards", good, map[string]string{"Origin": mainOrigin, "Cookie": "__Host-vinaire_session=sess-viewer; __Host-vinaire_session=x"})
			return res.StatusCode
		}(), 401},
		"old name": {func() int {
			res, _ := rig.do(t, "POST", "vinaire.example.test", "/api/v1/port-forwards", good, map[string]string{"Origin": mainOrigin, "Cookie": "vinaire_session=sess-viewer"})
			return res.StatusCode
		}(), 401},
	} {
		if got[0] != got[1] {
			t.Errorf("%s: %d, want %d", name, got[0], got[1])
		}
	}
}

func TestAnAppsHostRefuses(t *testing.T) {
	rig := newHostRig(t)
	host, cookie := rig.signedIn(t, "web")
	other, _ := rig.signedIn(t, "db")
	for name, c := range map[string]struct {
		host, path string
		header     map[string]string
		want       int
	}{
		"no cookie":                  {host, "/", nil, 401},
		"Vinaire's session":          {host, "/", map[string]string{"Cookie": "__Host-vinaire_session=sess-viewer"}, 401},
		"another app's cookie":       {other, "/", map[string]string{"Cookie": cookie}, 401},
		"two cookies":                {host, "/", map[string]string{"Cookie": cookie + "; " + cookie}, 401},
		"a name that is no label":    {"x." + portsDomain, "/", map[string]string{"Cookie": cookie}, 404},
		"a sibling's fetch":          {host, "/", map[string]string{"Cookie": cookie, "Sec-Fetch-Site": "same-site", "Sec-Fetch-Mode": "cors", "Origin": "https://" + other}, 403},
		"a sibling's websocket":      {host, "/ws", map[string]string{"Cookie": cookie, "Connection": "Upgrade", "Upgrade": "websocket", "Origin": "https://" + other}, 403},
		"a service worker":           {host, "/sw.js", map[string]string{"Cookie": cookie, "Service-Worker": "script", "Sec-Fetch-Site": "same-origin"}, 403},
		"the API's path without one": {host, "/api/v1/pods", nil, 401},
	} {
		if res, body := rig.do(t, "GET", c.host, c.path, "", c.header); res.StatusCode != c.want {
			t.Errorf("%s: %d %s, want %d", name, res.StatusCode, body, c.want)
		}
	}
	// the API's paths there are the pod's
	res, body := rig.do(t, "GET", host, "/api/v1/pods", "", map[string]string{"Cookie": cookie})
	if res.StatusCode != 200 || !strings.Contains(body, `"uri":"/api/v1/pods"`) {
		t.Errorf("%d %s", res.StatusCode, body)
	}
}

func TestAForwardedAppsWebSocketEndsWithItsSession(t *testing.T) {
	rig := newHostRig(t)
	host, cookie := rig.signedIn(t, "web")
	c, err := net.Dial("tcp", rig.addr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	_ = c.SetDeadline(time.Now().Add(20 * time.Second))
	if _, err := fmt.Fprintf(c, "GET /ws HTTP/1.1\r\nHost: %s\r\nCookie: %s\r\nOrigin: https://%s\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n", host, cookie, host); err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(c)
	res, err := http.ReadResponse(br, &http.Request{Method: "GET"})
	if err != nil || res.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("upgrade: %v %+v", err, res)
	}
	echo(t, c, br)
	rig.hs.mgr.Sessions.Delete("sess-viewer")
	_ = ended(t, br)
	rig.hs.assertRecorded(t, "portforward-ended", "web")
	if res, _ := rig.do(t, "GET", host, "/", "", map[string]string{"Cookie": cookie}); res.StatusCode != http.StatusUnauthorized {
		t.Errorf("after sign-out: %d", res.StatusCode)
	}
}

// A right taken away in the cluster closes what is open on an app's host too (Roadmap Phase 171).
func TestAForwardedAppsWebSocketEndsWhenTheRightIsTakenAway(t *testing.T) {
	rig := newHostRig(t)
	host, cookie := rig.signedIn(t, "web")
	c, err := net.Dial("tcp", rig.addr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	_ = c.SetDeadline(time.Now().Add(20 * time.Second))
	if _, err := fmt.Fprintf(c, "GET /ws HTTP/1.1\r\nHost: %s\r\nCookie: %s\r\nOrigin: https://%s\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n", host, cookie, host); err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(c)
	res, err := http.ReadResponse(br, &http.Request{Method: "GET"})
	if err != nil || res.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("upgrade: %v %+v", err, res)
	}
	echo(t, c, br)
	rig.hs.api.mu.Lock()
	rig.hs.api.noForward = map[string]bool{"viewer": true}
	rig.hs.api.mu.Unlock()
	_ = ended(t, br)
	deadline := time.Now().Add(10 * time.Second)
	for {
		for _, e := range rig.hs.records(t) {
			if e.Action == "portforward-ended" && e.Name == "web" && e.Detail["reason"] == "rights-revoked" {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("no portforward-ended record says the right was taken away")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// Roadmap Phase 174: no code is kept for somebody the cluster would not let into the pod, or when it can't be asked.
func TestOpeningAForwardedAppAsksTheClusterAsTheCaller(t *testing.T) {
	rig := newHostRig(t)
	open := func() int {
		res, _ := rig.do(t, "POST", "vinaire.example.test", "/api/v1/port-forwards", `{"namespace":"app","pod":"web","port":8080}`,
			map[string]string{"Origin": mainOrigin, "Cookie": "__Host-vinaire_session=sess-viewer", "X-Cluster": "home"})
		return res.StatusCode
	}
	rig.hs.api.mu.Lock()
	rig.hs.api.noForward = map[string]bool{"viewer": true}
	rig.hs.api.mu.Unlock()
	if got := open(); got != http.StatusForbidden {
		t.Errorf("the cluster says no: %d", got)
	}
	rig.hs.api.mu.Lock()
	rig.hs.api.noForward = nil
	rig.hs.api.noReview = true
	rig.hs.api.mu.Unlock()
	if got := open(); got != http.StatusServiceUnavailable {
		t.Errorf("the cluster can't be asked: %d", got)
	}
	for _, e := range rig.hs.records(t) {
		if e.Action == "portforward-open" {
			t.Errorf("a refused opening was recorded as one: %+v", e)
		}
	}
	rig.hs.api.mu.Lock()
	rig.hs.api.noReview = false
	asked := len(rig.hs.api.asked)
	rig.hs.api.mu.Unlock()
	if got := open(); got != http.StatusOK {
		t.Fatalf("allowed: %d", got)
	}
	rig.hs.api.mu.Lock()
	defer rig.hs.api.mu.Unlock()
	if len(rig.hs.api.asked) != asked+1 || !strings.HasSuffix(rig.hs.api.asked[asked], "/pods/create") {
		t.Errorf("reviews: %v", rig.hs.api.asked[asked:])
	}
}
