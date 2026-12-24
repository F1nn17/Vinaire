package api

import (
	"net/url"
	"strings"
	"testing"
)

// Roadmap Phase 143 (CodeQL go/bad-redirect-check): a redirect from a pod that starts with "/" is always given the proxy's
// prefix, so "/\host" or "/%2F%2Fhost" stays a path of Vinaire's origin and can't become a redirect to another host.
func TestAPodsRootRelativeRedirectStaysUnderTheProxy(t *testing.T) {
	const prefix = "/proxy/c/ns/pod/8080"
	for _, loc := range []string{"/", "/app", `/\evil.example`, `/\/evil.example`, "/%2F%2Fevil.example", "/ /evil.example", "/\t/evil.example"} {
		got := rewriteProxyLocation(loc, prefix, "pod:8080")
		if !strings.HasPrefix(got, prefix+"/") {
			t.Errorf("%q left the proxy: %q", loc, got)
		}
		if u, err := url.Parse(got); err == nil && (u.Host != "" || u.Scheme != "") {
			t.Errorf("%q names a host: %q", loc, got)
		}
	}
	if got := rewriteProxyLocation("http://pod:8080/x?y=1", prefix, "pod:8080"); got != prefix+"/x?y=1" {
		t.Errorf("the pod's own address: %q", got)
	}
}
