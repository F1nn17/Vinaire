// Package forwardhost is the pure part of serving forwarded apps on hosts of their own (Roadmap Phase 170,
// docs/adr/port-forward-hosts.md): which Host is one of those, what a label is, which requests an app's host takes,
// and which cookies pass between the browser and the pod. It reads no cluster, store or configuration.
package forwardhost

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base32"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"
)

const (
	// CookieName is the cookie of an app's host. __Host-: a browser takes it only with Secure, Path=/ and no Domain,
	// so no other host (another forwarded app included) can set one that this host would receive.
	CookieName = "__Host-vinaire_forward"
	// HandoffPath is the one path of an app's host that is Vinaire's own: it takes the single-use code.
	HandoffPath = "/_vinaire/handoff"
	labelLength = 32 // 160 bits in base32
)

var (
	domainLabelRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	hostLabelRe   = regexp.MustCompile(`^[a-z2-7]{32}$`)
	numberRe      = regexp.MustCompile(`^[0-9]+$`)
	labelEncoding = base32.NewEncoding("abcdefghijklmnopqrstuvwxyz234567").WithPadding(base32.NoPadding)
)

// Domain is the operator's wildcard domain: apps are served on <label>.<name>[:port]. The zero value is "off".
type Domain struct{ name, port string }

// Parse reads PORTFORWARD_DOMAIN: "ports.example.com" or "ports.example.com:8443". Empty is off.
func Parse(s string) (Domain, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return Domain{}, nil
	}
	bad := errors.New("PORTFORWARD_DOMAIN must be a lower-case DNS name such as ports.example.com (optionally :port), without a scheme, a path or *")
	name, port, hasPort := strings.Cut(s, ":")
	if hasPort {
		n, err := strconv.Atoi(port)
		if err != nil || !numberRe.MatchString(port) || n < 1 || n > 65535 {
			return Domain{}, bad
		}
		if n == 443 {
			port = ""
		}
	}
	labels := strings.Split(name, ".")
	if len(labels) < 2 || len(name) > 253-labelLength-1 || numberRe.MatchString(labels[len(labels)-1]) {
		return Domain{}, bad
	}
	for _, l := range labels {
		if !domainLabelRe.MatchString(l) {
			return Domain{}, bad
		}
	}
	return Domain{name: name, port: port}, nil
}

// Enabled: a domain is configured.
func (d Domain) Enabled() bool { return d.name != "" }

// String is the domain as configured ("" when off).
func (d Domain) String() string {
	if d.port != "" {
		return d.name + ":" + d.port
	}
	return d.name
}

// Host is the host[:port] of an app's label.
func (d Domain) Host(label string) string { return label + "." + d.String() }

// Origin is the origin of an app's label. Always https.
func (d Domain) Origin(label string) string { return "https://" + d.Host(label) }

// Source is the CSP source of every app's host: what the main pages may post a form to.
func (d Domain) Source() string { return "https://*." + d.String() }

// Contains says whether a hostname (no port) is a name under the domain.
func (d Domain) Contains(hostname string) bool {
	return d.Enabled() && strings.HasSuffix(strings.TrimRight(asciiLower(hostname), ". "), "."+d.name)
}

// Classify reads a request's Host, and nothing else: no forwarded header names a host here. apps says the name is
// under the domain, so the request must not reach anything of Vinaire's but the proxy. label is set only when the Host
// is exactly <label>.<domain>, with or without a port; an apps host without one gets nothing.
func (d Domain) Classify(host string) (apps bool, label string) {
	if !d.Enabled() {
		return false, ""
	}
	host = asciiLower(host)
	hostname, port, hasPort := strings.Cut(host, ":")
	if !d.Contains(hostname) {
		return false, ""
	}
	if hasPort && !numberRe.MatchString(port) {
		return true, ""
	}
	l, ok := strings.CutSuffix(hostname, "."+d.name)
	if !ok || !hostLabelRe.MatchString(l) {
		return true, ""
	}
	return true, l
}

// asciiLower lower-cases A-Z only: strings.ToLower would turn some other letters into ASCII ones.
func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b)
}

// Label is the opaque name of one target: an HMAC under a key only Vinaire has, so it says nothing about the cluster,
// the namespace or the pod, and cannot be worked out from them.
func Label(key []byte, parts ...string) string {
	m := hmac.New(sha256.New, key)
	for _, p := range parts {
		_, _ = m.Write([]byte(strconv.Itoa(len(p)) + ":" + p))
	}
	return labelEncoding.EncodeToString(m.Sum(nil))[:labelLength]
}

// RequestAllowed judges a request to an app's host, whose own origin is own. SameSite does not separate these hosts
// from each other (they are one site), so what another origin asks of an app is refused here: everything but a person
// being taken to a page (a top-level GET navigation).
func RequestAllowed(r *http.Request, own string) bool {
	site := r.Header.Get("Sec-Fetch-Site") // set by the browser; a page cannot write it
	if site == "same-origin" {
		return true
	}
	upgrade := r.Header.Get("Upgrade") != ""
	switch site {
	case "", "none": // no fetch metadata (some WebSocket handshakes, old browsers, tools), or typed/bookmarked
		origin := r.Header.Get("Origin")
		return origin == "" || origin == own
	default:
		return !upgrade && (r.Method == http.MethodGet || r.Method == http.MethodHead) &&
			r.Header.Get("Sec-Fetch-Mode") == "navigate" && r.Header.Get("Sec-Fetch-Dest") == "document"
	}
}

// reservedCookie is a name the pod may neither set nor receive: Vinaire's own, under any prefix or casing.
func reservedCookie(name string) bool {
	n := asciiLower(strings.TrimSpace(name))
	for {
		rest, found := strings.CutPrefix(n, "__host-")
		if !found {
			rest, found = strings.CutPrefix(n, "__secure-")
		}
		if !found {
			return strings.HasPrefix(n, "vinaire")
		}
		n = rest
	}
}

// FilterSetCookie is one Set-Cookie line of a pod as the browser may get it: without Domain, so it stays on the app's
// own host; refused (ok=false) when it has no name, a name of Vinaire's, or a control character.
func FilterSetCookie(line string) (out string, ok bool) {
	for i := 0; i < len(line); i++ {
		if (line[i] < 0x20 && line[i] != '\t') || line[i] == 0x7f {
			return "", false
		}
	}
	parts := strings.Split(line, ";")
	name, _, pair := strings.Cut(parts[0], "=")
	// a nameless cookie is sent as its value alone, which can read as another cookie
	if !pair || strings.TrimSpace(name) == "" || reservedCookie(name) {
		return "", false
	}
	kept := parts[:1]
	for _, p := range parts[1:] {
		attr, _, _ := strings.Cut(p, "=")
		if asciiLower(strings.TrimSpace(attr)) != "domain" {
			kept = append(kept, p)
		}
	}
	return strings.Join(kept, ";"), true
}

// FilterCookieHeader is the Cookie header the pod gets: the app's cookies, none of Vinaire's.
func FilterCookieHeader(values []string) string {
	var kept []string
	for _, v := range values {
		for _, pair := range strings.Split(v, ";") {
			pair = strings.TrimSpace(pair)
			name, _, found := strings.Cut(pair, "=")
			if !found || reservedCookie(name) {
				continue
			}
			kept = append(kept, pair)
		}
	}
	return strings.Join(kept, "; ")
}
