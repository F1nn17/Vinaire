package kubeclient

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/remotecommand"

	"github.com/f1nn17/vinaire/backend/internal/netguard"
)

func stream(t *testing.T, cfg *rest.Config, server string) error {
	t.Helper()
	u, err := url.Parse(server + "/api/v1/namespaces/a/pods/p/exec")
	if err != nil {
		t.Fatal(err)
	}
	ex, err := NewSPDYExecutor(cfg, http.MethodPost, u)
	if err != nil {
		t.Fatal(err)
	}
	return ex.StreamWithContext(context.Background(), remotecommand.StreamOptions{Stdout: io.Discard})
}

// The cloud metadata address is refused by the guard before anything is sent, so this needs no server and no network.
func TestSPDYGoesThroughTheDialGuard(t *testing.T) {
	cfg := &rest.Config{Host: "https://169.254.169.254:6443", Dial: netguard.DialContext(true)}
	err := stream(t, cfg, cfg.Host)
	if err == nil || !strings.Contains(err.Error(), "refusing to connect") {
		t.Fatalf("a guarded config reached a forbidden address over SPDY: %v", err)
	}
}

// The HTTP proxy is still chosen by the config, and the connection to the proxy is guarded too.
func TestSPDYKeepsTheProxyAndGuardsTheConnectionToIt(t *testing.T) {
	var connects atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodConnect {
			connects.Add(1)
		}
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer proxy.Close()

	through := func(proxyURL string) error {
		pu, err := url.Parse(proxyURL)
		if err != nil {
			t.Fatal(err)
		}
		cfg := &rest.Config{Host: "https://cluster.invalid:6443", Dial: netguard.DialContext(true),
			Proxy: func(*http.Request) (*url.URL, error) { return pu, nil }}
		return stream(t, cfg, cfg.Host)
	}
	if err := through(proxy.URL); err == nil || connects.Load() != 1 {
		t.Fatalf("the configured proxy wasn't used: connects=%d err=%v", connects.Load(), err)
	}
	for _, forbidden := range []string{"http://169.254.169.254:3128", "socks5://169.254.169.254:1080"} {
		if err := through(forbidden); err == nil || !strings.Contains(err.Error(), "refusing to connect") {
			t.Fatalf("a proxy at a forbidden address was dialled (%s): %v", forbidden, err)
		}
	}
}

// The guard changes the socket only: the server's certificate is still verified, and a correct CA still works.
func TestSPDYStillVerifiesTLSAndSendsTheCredential(t *testing.T) {
	var auth atomic.Value
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth.Store(r.Header.Get("Authorization"))
		w.WriteHeader(http.StatusForbidden)
	}))
	defer srv.Close()

	untrusted := &rest.Config{Host: srv.URL, BearerToken: "t", Dial: netguard.DialContext(true)}
	if err := stream(t, untrusted, srv.URL); err == nil || !strings.Contains(err.Error(), "certificate") || auth.Load() != nil {
		t.Fatalf("an unverified server was spoken to: %v", err)
	}

	ca := pemOf(srv.Certificate())
	trusted := &rest.Config{Host: srv.URL, BearerToken: "t", Dial: netguard.DialContext(true),
		TLSClientConfig: rest.TLSClientConfig{CAData: ca}}
	_ = stream(t, trusted, srv.URL)
	if got, _ := auth.Load().(string); got != "Bearer t" {
		t.Fatalf("the upgrade request arrived with %q", got)
	}
}

// The operator's own clusters carry no Dial and keep client-go's transport.
func TestSPDYWithoutAGuardIsClientGos(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusForbidden)
	}))
	defer srv.Close()
	cfg := &rest.Config{Host: srv.URL, TLSClientConfig: rest.TLSClientConfig{CAData: pemOf(srv.Certificate())}}
	_ = stream(t, cfg, srv.URL)
	if hits.Load() != 1 {
		t.Fatalf("hits=%d", hits.Load())
	}
}

func pemOf(c *x509.Certificate) []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.Raw})
}
