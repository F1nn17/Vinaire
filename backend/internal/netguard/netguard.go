// Package netguard is the HTTP client Vinaire uses whenever the *server* fetches
// something on a user's behalf (Helm repositories, OCI registries, git
// repositories): it refuses to connect to addresses that would turn the fetch
// into an attack on the machine Vinaire runs on or on its cloud — loopback,
// link-local (the cloud metadata service lives at 169.254.169.254), multicast
// and unspecified addresses. Private ranges are allowed: that is where
// self-hosted repositories live.
package netguard

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"syscall"
	"time"
)

// Forbidden reports addresses a server-side fetch must never reach.
func Forbidden(ip net.IP) bool {
	return ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsUnspecified() || ip.IsMulticast() || ip.IsInterfaceLocalMulticast()
}

// Options relax the guard for local development and tests only.
type Options struct {
	// AllowLoopback permits connecting to 127.0.0.0/8 and ::1, and — because a
	// loopback test server rarely has TLS — redirects and URLs that aren't
	// https. Never set it on a real deployment.
	AllowLoopback bool
	// AllowHTTPOnPrivate permits plain http:// URLs — but only to a private address, decided on the
	// address actually connected to: RFC 1918, the carrier-grade range 100.64.0.0/10 (what NetBird and
	// Tailscale hand out) and IPv6 unique-local. An http:// URL that resolves anywhere else is
	// refused, so the setting cannot turn into plain text over the internet. For a home server on a
	// private network that has no certificate; the operator turns it on, a request never can.
	AllowHTTPOnPrivate bool
	// Timeout bounds one whole request (0 = 30s).
	Timeout time.Duration
	// EgressAllow, when set, is the operator's allowlist (EGRESS_ALLOW_CIDRS): a destination outside it is refused,
	// on the address actually connected to and on every redirect. It only ever narrows: loopback, link-local and the
	// rest of Forbidden stay refused even when listed. nil = no allowlist (today's behaviour). Roadmap Phase 116.
	EgressAllow *Allowlist
}

// Allowlist is a set of networks a guarded client may reach. The zero value allows nothing.
type Allowlist struct{ nets []*net.IPNet }

// Allows reports whether ip is inside the list.
func (a *Allowlist) Allows(ip net.IP) bool {
	if a == nil {
		return true
	}
	for _, n := range a.nets {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

// Limits of ParseAllowlist: an entry is a plain address or a CIDR, nothing else.
const (
	maxAllowEntries  = 64
	maxAllowEntryLen = 64
)

// ParseAllowlist reads "10.0.0.0/8, 192.168.1.5, fd00::/8" (separated by commas, spaces or semicolons). Each entry
// must be an IP address or a CIDR; a host name, a URL, a wildcard, a "/0" network (that is "everything") and more than
// maxAllowEntries entries are errors. An empty text means no allowlist (nil).
func ParseAllowlist(text string) (*Allowlist, error) {
	fields := strings.FieldsFunc(text, func(r rune) bool { return r == ',' || r == ';' || r == ' ' || r == '\t' || r == '\n' || r == '\r' })
	if len(fields) == 0 {
		return nil, nil
	}
	if len(fields) > maxAllowEntries {
		return nil, fmt.Errorf("at most %d entries", maxAllowEntries)
	}
	a := &Allowlist{}
	for _, f := range fields {
		if len(f) > maxAllowEntryLen {
			return nil, errors.New("an entry is too long")
		}
		if ip := net.ParseIP(f); ip != nil {
			bits := 128
			if ip4 := ip.To4(); ip4 != nil {
				ip, bits = ip4, 32
			}
			a.nets = append(a.nets, &net.IPNet{IP: ip, Mask: net.CIDRMask(bits, bits)})
			continue
		}
		_, n, err := net.ParseCIDR(f)
		if err != nil {
			return nil, fmt.Errorf("%q is not an IP address or a CIDR", f)
		}
		if ones, _ := n.Mask.Size(); ones == 0 {
			return nil, fmt.Errorf("%q allows everything: leave the list empty instead", f)
		}
		a.nets = append(a.nets, n)
	}
	return a, nil
}

// EgressAllowlist is the operator's EGRESS_ALLOW_CIDRS. Unset: nil (no allowlist). A value that does not parse fails
// CLOSED — a list that allows nothing — and is logged, rather than silently dropping the restriction.
func EgressAllowlist() *Allowlist {
	a, err := ParseAllowlist(os.Getenv("EGRESS_ALLOW_CIDRS"))
	if err != nil {
		slog.Error("EGRESS_ALLOW_CIDRS is invalid - every guarded outbound request that uses it will be refused", "error", err)
		return &Allowlist{}
	}
	return a
}

// checkDest is the one decision about a connected address: Forbidden (unless loopback is allowed), then the allowlist.
func checkDest(ip net.IP, allowLoopback bool, allow *Allowlist) error {
	if Forbidden(ip) && !(allowLoopback && ip.IsLoopback()) {
		return fmt.Errorf("refusing to connect to %s", ip)
	}
	if allow != nil && !(allowLoopback && ip.IsLoopback()) && !allow.Allows(ip) {
		return fmt.Errorf("refusing to connect to %s: outside EGRESS_ALLOW_CIDRS", ip)
	}
	return nil
}

var privateRanges = func() []*net.IPNet {
	var out []*net.IPNet
	for _, c := range []string{"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "100.64.0.0/10", "fc00::/7"} {
		_, n, err := net.ParseCIDR(c)
		if err != nil {
			panic(err)
		}
		out = append(out, n)
	}
	return out
}()

// IsPrivate reports addresses on a private network: RFC 1918, 100.64.0.0/10 and IPv6 unique-local.
// Loopback and link-local are not private here — Forbidden keeps refusing those.
func IsPrivate(ip net.IP) bool {
	if ip == nil || Forbidden(ip) {
		return false
	}
	for _, n := range privateRanges {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

// DialContext is a dial function with the same guard, for clients that don't go
// through net/http's transport (client-go's rest.Config.Dial). Loopback is
// allowed when allowLoopback is set: a Kubernetes API on 127.0.0.1 is a normal
// thing (k3d, kind), while link-local, multicast and unspecified never are.
func DialContext(allowLoopback bool) func(ctx context.Context, network, address string) (net.Conn, error) {
	return Dialer(allowLoopback).DialContext
}

// Dialer is DialContext for a transport that takes a *net.Dialer and not a function (client-go's SPDY round
// tripper, through internal/kubeclient).
func Dialer(allowLoopback bool) *net.Dialer {
	return &net.Dialer{
		Timeout: 10 * time.Second,
		Control: func(_, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return err
			}
			ip := net.ParseIP(host)
			if ip == nil {
				return fmt.Errorf("refusing to connect to %q", host)
			}
			if Forbidden(ip) && !(allowLoopback && ip.IsLoopback()) {
				return fmt.Errorf("refusing to connect to %s", ip)
			}
			return nil
		},
	}
}

// Client returns an HTTP client with the guard. The check runs in the dialer's
// Control hook, on the address actually being connected to, so a hostname that
// resolves somewhere forbidden (or changes between lookups) can't get past it.
func Client(opts Options) *http.Client {
	timeout := opts.Timeout
	if timeout == 0 {
		timeout = 30 * time.Second
	}
	dialer := &net.Dialer{
		Timeout: 10 * time.Second,
		Control: func(_, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return err
			}
			ip := net.ParseIP(host)
			if ip == nil {
				return fmt.Errorf("refusing to connect to %q", host)
			}
			return checkDest(ip, opts.AllowLoopback, opts.EgressAllow)
		},
	}
	newTransport := func(d *net.Dialer, privateOnly bool) *http.Transport {
		return &http.Transport{
			Proxy:                 guardProxy(http.ProxyFromEnvironment, opts.AllowLoopback, privateOnly, opts.EgressAllow),
			DialContext:           d.DialContext,
			TLSHandshakeTimeout:   10 * time.Second,
			ResponseHeaderTimeout: 20 * time.Second,
			MaxIdleConns:          10,
			IdleConnTimeout:       30 * time.Second,
		}
	}
	tr := http.RoundTripper(newTransport(dialer, false))
	if opts.AllowHTTPOnPrivate {
		// plain http goes through a dialer that connects to private addresses only
		plain := &net.Dialer{
			Timeout: 10 * time.Second,
			Control: func(_, address string, _ syscall.RawConn) error {
				host, _, err := net.SplitHostPort(address)
				if err != nil {
					return err
				}
				if ip := net.ParseIP(host); !IsPrivate(ip) {
					return fmt.Errorf("refusing plain http to %s: only private-network addresses may be reached without TLS", host)
				}
				if !opts.EgressAllow.Allows(net.ParseIP(host)) {
					return fmt.Errorf("refusing to connect to %s: outside EGRESS_ALLOW_CIDRS", host)
				}
				return nil
			},
		}
		tr = &schemeTransport{https: tr, http: newTransport(plain, true)}
	}
	return &http.Client{
		Transport: tr,
		Timeout:   timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("too many redirects")
			}
			if req.URL.Scheme != "https" && !opts.AllowLoopback {
				// plain http is only followed from plain http (never downgraded from https), and
				// the plain transport still connects to private addresses only
				if !(opts.AllowHTTPOnPrivate && req.URL.Scheme == "http" && len(via) > 0 && via[len(via)-1].URL.Scheme == "http") {
					return errors.New("refusing to follow a redirect away from https")
				}
			}
			return nil
		},
	}
}

// schemeTransport sends https requests through the ordinary guarded transport and plain http through
// one that reaches private addresses only.
type schemeTransport struct {
	https, http http.RoundTripper
}

func (t *schemeTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Scheme == "http" {
		return t.http.RoundTrip(req)
	}
	return t.https.RoundTrip(req)
}

// GuardProxy wraps a proxy selector (http.ProxyFromEnvironment). Through a proxy the dialer only ever sees the
// proxy's address, so the target's own address would escape the Control hook; here the target host is resolved
// and held to the same rules (Forbidden, or IsPrivate when privateOnly) before a proxy is returned. A proxy
// that is not needed (selector returns nil) changes nothing.
func GuardProxy(base func(*http.Request) (*url.URL, error), allowLoopback, privateOnly bool) func(*http.Request) (*url.URL, error) {
	return guardProxy(base, allowLoopback, privateOnly, nil)
}

func guardProxy(base func(*http.Request) (*url.URL, error), allowLoopback, privateOnly bool, allow *Allowlist) func(*http.Request) (*url.URL, error) {
	if base == nil {
		return nil
	}
	return func(req *http.Request) (*url.URL, error) {
		pu, err := base(req)
		if err != nil || pu == nil {
			return pu, err
		}
		host := req.URL.Hostname()
		ips := []net.IP{net.ParseIP(host)}
		if ips[0] == nil {
			ips, err = net.LookupIP(host)
			if err != nil || len(ips) == 0 {
				return nil, fmt.Errorf("refusing to use a proxy for %q: the name does not resolve", host)
			}
		}
		for _, ip := range ips {
			if privateOnly {
				if !IsPrivate(ip) {
					return nil, fmt.Errorf("refusing plain http to %s through a proxy: only private-network addresses may be reached without TLS", ip)
				}
				continue
			}
			if err := checkDest(ip, allowLoopback, allow); err != nil {
				return nil, fmt.Errorf("refusing to reach %s through a proxy: %w", ip, err)
			}
		}
		return pu, nil
	}
}
