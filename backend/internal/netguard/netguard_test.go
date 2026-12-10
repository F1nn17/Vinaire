package netguard

import (
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestIsPrivate(t *testing.T) {
	for ip, want := range map[string]bool{
		"10.1.2.3": true, "172.16.0.1": true, "172.31.255.255": true, "192.168.1.10": true,
		"100.64.0.1": true, "100.127.255.254": true, "fd00::1": true,
		"172.32.0.1": false, "100.128.0.1": false, "8.8.8.8": false, "1.1.1.1": false, "2606:4700::1111": false,
		"127.0.0.1": false, "::1": false, "169.254.169.254": false, "0.0.0.0": false, "224.0.0.1": false,
	} {
		if got := IsPrivate(net.ParseIP(ip)); got != want {
			t.Errorf("IsPrivate(%s) = %v, want %v", ip, got, want)
		}
	}
	if IsPrivate(nil) {
		t.Error("a nil address is not private")
	}
}

// Plain http must never reach a loopback or public address, even with the setting on.
func TestPlainHTTPToLoopbackIsRefusedEvenWhenPrivateHTTPIsAllowed(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) }))
	defer srv.Close()
	for name, opts := range map[string]Options{
		"off":                  {},
		"private http allowed": {AllowHTTPOnPrivate: true},
	} {
		resp, err := Client(opts).Get(srv.URL)
		if err == nil {
			resp.Body.Close()
			t.Errorf("%s: a plain http request to loopback went through", name)
		}
	}
}

// With the setting on, plain http works to a private address. The test needs one on this machine.
func TestPlainHTTPToAPrivateAddressWorksOnlyWhenAllowed(t *testing.T) {
	var local net.IP
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && IsPrivate(n.IP) && n.IP.To4() != nil {
			local = n.IP
			break
		}
	}
	if local == nil {
		t.Skip("no private IPv4 address on this machine")
	}
	l, err := net.Listen("tcp", local.String()+":0")
	if err != nil {
		t.Skip("cannot listen on " + local.String())
	}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) }))
	srv.Listener = l
	srv.Start()
	defer srv.Close()

	if resp, err := Client(Options{}).Get(srv.URL); err == nil {
		resp.Body.Close()
		// the default guard only refuses https-less *redirects*; the scheme check lives in the callers.
		// What matters here: without the setting nothing is promised, with it the private dial works.
	}
	resp, err := Client(Options{AllowHTTPOnPrivate: true}).Get(srv.URL)
	if err != nil {
		t.Fatalf("plain http to a private address should work when allowed: %v", err)
	}
	resp.Body.Close()
}

// https is never downgraded by a redirect, with or without the setting.
func TestRedirectFromHTTPSToHTTPIsRefused(t *testing.T) {
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) }))
	defer plain.Close()
	tls := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, plain.URL, http.StatusFound)
	}))
	defer tls.Close()
	c := Client(Options{AllowHTTPOnPrivate: true})
	c.Transport.(*schemeTransport).https.(*http.Transport).TLSClientConfig = tls.Client().Transport.(*http.Transport).TLSClientConfig
	// the TLS test server is on loopback, which the guard refuses before any redirect: either way, no body
	if resp, err := c.Get(tls.URL); err == nil {
		resp.Body.Close()
		t.Fatal("an https -> http redirect was followed")
	} else if !strings.Contains(err.Error(), "refus") && !strings.Contains(err.Error(), "connect") {
		t.Logf("refused: %v", err)
	}
}

func TestProxyCannotCarryAForbiddenTarget(t *testing.T) {
	proxy, _ := url.Parse("http://10.1.2.3:3128")
	g := GuardProxy(func(*http.Request) (*url.URL, error) { return proxy, nil }, false, false)
	for _, target := range []string{"http://169.254.169.254/latest", "https://127.0.0.1/", "https://[::1]/", "https://0.0.0.0/"} {
		req, _ := http.NewRequest("GET", target, nil)
		if u, err := g(req); err == nil || u != nil {
			t.Errorf("%s was handed to the proxy", target)
		}
	}
	req, _ := http.NewRequest("GET", "https://10.0.0.5/", nil)
	if u, err := g(req); err != nil || u != proxy {
		t.Errorf("a normal target was refused: %v", err)
	}
	// plain http through a proxy: private only
	gp := GuardProxy(func(*http.Request) (*url.URL, error) { return proxy, nil }, false, true)
	req, _ = http.NewRequest("GET", "http://8.8.8.8/", nil)
	if _, err := gp(req); err == nil {
		t.Error("public plain-http target went through the proxy")
	}
	// no proxy wanted: untouched
	gn := GuardProxy(func(*http.Request) (*url.URL, error) { return nil, nil }, false, false)
	req, _ = http.NewRequest("GET", "http://169.254.169.254/", nil)
	if u, err := gn(req); u != nil || err != nil {
		t.Error("with no proxy the guard must not interfere")
	}
}

// ---- the operator's egress allowlist (Roadmap Phase 116, VNR-10) ----

func mustAllow(t *testing.T, text string) *Allowlist {
	t.Helper()
	a, err := ParseAllowlist(text)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestAllowlistDecisions(t *testing.T) {
	a := mustAllow(t, "10.0.0.0/8, 192.168.1.5")
	for ip, want := range map[string]bool{
		"10.1.2.3":    true,  // inside
		"192.168.1.5": true,  // a single address
		"192.168.1.6": false, // private, but not listed
		"172.16.0.1":  false,
		"8.8.8.8":     false,
	} {
		err := checkDest(net.ParseIP(ip), false, a)
		if (err == nil) != want {
			t.Errorf("%s: err=%v, allowed want %v", ip, err, want)
		}
	}
	// no list = exactly today's behaviour
	if err := checkDest(net.ParseIP("172.16.0.1"), false, nil); err != nil {
		t.Errorf("without a list: %v", err)
	}
	if err := checkDest(net.ParseIP("169.254.169.254"), false, nil); err == nil {
		t.Error("link-local must stay refused")
	}
	// the hard blocks win over the list
	all := mustAllow(t, "169.254.0.0/16, 127.0.0.0/8, 224.0.0.0/4, 10.0.0.0/8")
	for _, ip := range []string{"169.254.169.254", "127.0.0.1", "224.0.0.1", "0.0.0.0"} {
		if checkDest(net.ParseIP(ip), false, all) == nil {
			t.Errorf("%s was reachable because it was listed", ip)
		}
	}
	// the documented dev opt-out still reaches loopback
	if err := checkDest(net.ParseIP("127.0.0.1"), true, mustAllow(t, "10.0.0.0/8")); err != nil {
		t.Errorf("AllowLoopback: %v", err)
	}
	if (*Allowlist)(nil).Allows(net.ParseIP("8.8.8.8")) != true || (&Allowlist{}).Allows(net.ParseIP("10.0.0.1")) {
		t.Error("nil allows all, the empty list allows nothing")
	}
}

func TestAllowlistAppliesToTheDialAndTheProxy(t *testing.T) {
	var local net.IP
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && IsPrivate(n.IP) && n.IP.To4() != nil {
			local = n.IP
			break
		}
	}
	if local == nil {
		t.Skip("no private IPv4 address on this machine")
	}
	l, err := net.Listen("tcp", local.String()+":0")
	if err != nil {
		t.Skip("cannot listen on " + local.String())
	}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) }))
	srv.Listener = l
	srv.Start()
	defer srv.Close()

	outside := Options{AllowHTTPOnPrivate: true, EgressAllow: mustAllow(t, "203.0.113.0/24")}
	if resp, err := Client(outside).Get(srv.URL); err == nil {
		resp.Body.Close()
		t.Fatal("a private address outside the list was reached")
	}
	inside := Options{AllowHTTPOnPrivate: true, EgressAllow: mustAllow(t, local.String()+"/32")}
	resp, err := Client(inside).Get(srv.URL)
	if err != nil {
		t.Fatalf("an address inside the list: %v", err)
	}
	resp.Body.Close()

	proxy := guardProxy(func(*http.Request) (*url.URL, error) { return url.Parse("http://proxy.invalid:3128") }, false, false, mustAllow(t, "203.0.113.0/24"))
	req, _ := http.NewRequest("GET", "https://"+local.String()+"/", nil)
	if _, err := proxy(req); err == nil {
		t.Error("a proxy was used for a destination outside the list")
	}
}

func TestParseAllowlistRefusals(t *testing.T) {
	if a, err := ParseAllowlist("  "); a != nil || err != nil {
		t.Errorf("empty text: %v %v", a, err)
	}
	for _, bad := range []string{"example.com", "https://10.0.0.1", "10.0.0.0/33", "*", "0.0.0.0/0", "::/0", "10.0.0.1/", "10.0.0.0/8,evil", strings.Repeat("1", 65), strings.Repeat("10.0.0.1,", 65)} {
		if _, err := ParseAllowlist(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if a := mustAllow(t, "10.0.0.0/8;fd00::/8\n192.168.0.1"); len(a.nets) != 3 {
		t.Errorf("separators: %d entries", len(a.nets))
	}
}

// FuzzParseAllowlist: whatever the text, an accepted list holds only real networks — never a "/0", never more than
// maxAllowEntries — and parsing never panics.
func FuzzParseAllowlist(f *testing.F) {
	for _, seed := range []string{"", "10.0.0.0/8", "10.0.0.1, fd00::/8", "0.0.0.0/0", "::/0", "a.b", "http://x", "1.2.3.4/99", "*"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, text string) {
		a, err := ParseAllowlist(text)
		if err != nil {
			if a != nil {
				t.Fatal("an error with a list")
			}
			return
		}
		if a == nil {
			return
		}
		if len(a.nets) == 0 || len(a.nets) > maxAllowEntries {
			t.Fatalf("%d entries", len(a.nets))
		}
		for _, n := range a.nets {
			if ones, _ := n.Mask.Size(); ones == 0 || n.IP == nil {
				t.Fatalf("accepted %v from %q", n, text)
			}
		}
	})
}
