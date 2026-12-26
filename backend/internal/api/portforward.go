package api

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	authzv1 "k8s.io/api/authorization/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/client-go/kubernetes"

	"github.com/f1nn17/vinaire/backend/internal/authn"
	"github.com/f1nn17/vinaire/backend/internal/clusters"
	"github.com/f1nn17/vinaire/backend/internal/k8s"
	"github.com/f1nn17/vinaire/backend/internal/safego"
)

// Roadmap Phase 26: an authenticated reverse HTTP proxy to a pod's port, at
//
//	/proxy/{cluster}/{namespace}/{pod}/{port}/…   (or {https:port} for TLS)
//
// Each proxied request dials the pod through the Kubernetes portforward
// subresource (internal/k8s.DialPodPort) — no OS port is opened on this
// server. Keep-alives are off, so every connection is tied to the request
// that needed it: close the tab and the request context cancels, the dial's
// conn closes, and the SPDY connection goes with it.
//
// The caller's own RBAC (`create` on `pods/portforward`) decides access.
//
// A request that stays open — an upgraded (WebSocket) connection, an event stream, a long download or poll — ends
// with its session, with the registry entry it was opened on (Roadmap Phase 165, stream.Guard) and with the caller's
// right to `create pods/portforward` on that pod (Roadmap Phase 171), like every other long-lived stream.
//
// Because the proxied page is served from Vinaire's own origin, a hostile or
// merely buggy pod web UI must not be able to act with the user's Vinaire
// session. So the proxy: sends the page with a `Content-Security-Policy:
// sandbox` (opaque origin — no access to Vinaire's cookie or same-origin
// API), never forwards the session Cookie/Authorization to the pod, and drops
// the pod's Set-Cookie (it could otherwise overwrite Vinaire's cookie).
//
// The pod also doesn't get to say that another origin may read its answers with the user's cookie: its
// Access-Control-Allow-Credentials is dropped, or a page on a sibling subdomain could (Roadmap Phase 167).
//
// Nor does the pod clear the browser's data: its Clear-Site-Data is dropped, or it could sign the person out of
// Vinaire (Roadmap Phase 170).
//
// A pod's interim (1xx) answers are read and dropped (Roadmap Phase 168): none of the above would apply to them. An
// upload that sends Expect: 100-continue is answered by Vinaire's own server.

const (
	maxConcurrentProxied = 32
	proxyResponseTimeout = 60 * time.Second
	// allowCredentials is the header a proxied answer never takes from the pod.
	allowCredentials = "Access-Control-Allow-Credentials"
	// clearSiteData clears cookies of the whole registrable domain: never taken from the pod either.
	clearSiteData = "Clear-Site-Data"
	// auditWindow dedupes the audit trail: a page load is many requests, but
	// one "this user reached this pod port" entry per window is what matters.
	auditWindow = time.Minute
)

var (
	proxySlots   = make(chan struct{}, maxConcurrentProxied)
	proxyAuditMu sync.Mutex
	proxyAudited = map[string]time.Time{}
)

// SessionGuard is stream.Guard's shape: a context that ends when parent does, when the session does, when the
// registry entry opened under cluster is removed or replaced and when the caller loses need; reason says why it ended
// it ("" if it did not).
type SessionGuard func(parent context.Context, auth *authn.Manager, sess *authn.Session, registry *clusters.Registry,
	cluster string, opened *clusters.Entry, need authzv1.ResourceAttributes) (ctx context.Context, reason func() string, stop context.CancelFunc)

// The stream.Reason… words the answer depends on.
const (
	guardSessionEnded       = "session-ended"
	guardRightsRevoked      = "rights-revoked"
	guardRightsUnverifiable = "rights-unverifiable"
)

// parseProxyTarget reads "8080" or "https:8443".
func parseProxyTarget(target string) (scheme string, port int, ok bool) {
	scheme = "http"
	if s, p, found := strings.Cut(target, ":"); found {
		if s != "http" && s != "https" {
			return "", 0, false
		}
		scheme, target = s, p
	}
	port, err := strconv.Atoi(target)
	if err != nil || port < 1 || port > 65535 {
		return "", 0, false
	}
	return scheme, port, true
}

func proxyAuditDue(key string) bool {
	proxyAuditMu.Lock()
	defer proxyAuditMu.Unlock()
	now := time.Now()
	for k, t := range proxyAudited {
		if now.Sub(t) > auditWindow {
			delete(proxyAudited, k)
		}
	}
	if _, seen := proxyAudited[key]; seen {
		return false
	}
	proxyAudited[key] = now
	return true
}

// PortForwardRedirect adds the trailing slash so a bare
// /proxy/{cluster}/{ns}/{pod}/{port} URL resolves relative links correctly.
func (h *Handler) PortForwardRedirect(w http.ResponseWriter, r *http.Request) {
	// Only ever to this route's own path plus a slash: it must stay a path on
	// this host (a "//host/..." value would be read as another site).
	if !strings.HasPrefix(r.URL.Path, "/proxy/") {
		http.NotFound(w, r)
		return
	}
	http.Redirect(w, r, r.URL.Path+"/", http.StatusPermanentRedirect) // #nosec G710 -- checked to be this route's own /proxy/ path above
}

// PortForwardProxy handles /proxy/{cluster}/{namespace}/{pod}/{target}/*.
// It must sit behind authn.Manager.Middleware.
func (h *Handler) PortForwardProxy(w http.ResponseWriter, r *http.Request) {
	clusterName := chi.URLParam(r, "cluster")
	namespace := chi.URLParam(r, "namespace")
	pod := chi.URLParam(r, "pod")
	scheme, port, ok := parseProxyTarget(chi.URLParam(r, "target"))
	if !ok {
		http.Error(w, "port must be a number 1-65535, optionally prefixed http: or https:", http.StatusBadRequest)
		return
	}
	if !k8sNameRe.MatchString(namespace) || !k8sNameRe.MatchString(pod) {
		http.Error(w, "invalid namespace or pod name", http.StatusBadRequest)
		return
	}

	entry, found := h.Clusters.Get(clusterName)
	sess, authed := authn.FromContext(r.Context())
	h.proxyToPod(w, r, proxyTarget{cluster: clusterName, entry: entry, found: found, sess: sess, authed: authed,
		namespace: namespace, pod: pod, scheme: scheme, port: port,
		prefix: fmt.Sprintf("/proxy/%s/%s/%s/%s", url.PathEscape(clusterName), namespace, pod, chi.URLParam(r, "target")),
		path:   "/" + chi.URLParam(r, "*")})
}

// proxyTarget is one request to a pod's port, from either way in: /proxy/ on Vinaire's host, or an app's own host
// (portforward_hosts.go).
type proxyTarget struct {
	cluster       string // the name the guard resolves
	entry         *clusters.Entry
	found, authed bool
	sess          *authn.Session

	namespace, pod, scheme string
	port                   int
	path, rawPath          string // what the pod is asked for
	prefix                 string // the path proxy's own prefix; "" on an app's host
	publicHost             string // the app's own host, as the browser names it; "" for the path proxy
}

// proxyToPod is everything both ways in share: the caller's own credential, the guard, the limits, the audit, no 1xx
// and no connection left open into the pod.
func (h *Handler) proxyToPod(w http.ResponseWriter, r *http.Request, t proxyTarget) {
	clusterName, namespace, pod, scheme, port := t.cluster, t.namespace, t.pod, t.scheme, t.port
	entry, sess := t.entry, t.sess
	if !t.found || entry == nil || entry.Clientset == nil {
		http.Error(w, "unknown cluster", http.StatusBadRequest)
		return
	}
	if !t.authed {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	cfg := entry.RESTConfig
	if h.Auth.Mode != authn.ModeDisabled {
		token, err := h.Auth.TokenForCluster(sess, entry.Name)
		if err != nil {
			http.Error(w, "this session is signed in to another cluster — sign in to this cluster to use it", http.StatusForbidden)
			return
		}
		cfg = entry.RESTConfigForToken(token)
	}
	if h.Guard == nil { // never a connection that nothing would end
		http.Error(w, "port forwarding is not available", http.StatusInternalServerError)
		return
	}
	clientset, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		http.Error(w, "failed to build kubernetes client: "+err.Error(), http.StatusInternalServerError)
		return
	}

	select {
	case proxySlots <- struct{}{}:
		defer func() { <-proxySlots }()
	default:
		http.Error(w, "too many concurrent proxied requests — try again shortly", http.StatusServiceUnavailable)
		return
	}

	hosted := t.publicHost != ""
	hostHeader := "localhost:" + strconv.Itoa(port)

	// What follows lasts as long as the session and the cluster it was opened on, not only as long as the two ends like.
	ctx, endedBy, stop := h.Guard(r.Context(), h.Auth, sess, h.Clusters, clusterName, entry,
		// the dial POSTs, which the API server authorizes as "create" on pods/portforward
		authzv1.ResourceAttributes{Verb: "create", Resource: "pods", Subresource: "portforward", Namespace: namespace, Name: pod})
	defer stop()
	r = r.WithContext(ctx)
	// What CORS_ALLOWED_ORIGINS' middleware has already said here is Vinaire's own, and stays.
	out := &cuttable{ResponseWriter: w, ownCredentials: slices.Clone(w.Header()[allowCredentials])}
	unhook := context.AfterFunc(ctx, func() {
		defer safego.Recover(safego.PortForward)
		if endedBy() != "" {
			out.cut()
		}
	})
	var fromPod, answeredHere bool
	defer func() {
		unhook()
		out.finish()
		why := endedBy()
		if why == "" {
			return
		}
		h.auditLog(r, "portforward-ended", namespace, pod, "port", port, "reason", why)
		// A body cut short must not look complete (without a length, only the connection's end says which it is).
		if fromPod && !answeredHere && !out.taken() {
			panic(http.ErrAbortHandler)
		}
	}()

	// Whatever way the request ends, nothing stays open into the pod. The transport and httputil.ReverseProxy answer
	// 502 to a "101 Switching Protocols" nobody asked for (or for another protocol) and leave the connection open
	// (Roadmap Phase 167).
	dialed := &podConns{}
	defer dialed.closeAll()

	transport := &http.Transport{
		// http.Transport dials on a goroutine of its own, which the router's recovery doesn't cover
		DialContext: func(ctx context.Context, _, _ string) (conn net.Conn, err error) {
			defer func() {
				if v := recover(); v != nil {
					conn, err = nil, safego.Report(safego.PortForward, v)
				}
			}()
			conn, err = k8s.DialPodPort(ctx, clientset, cfg, namespace, pod, port)
			if err == nil {
				dialed.add(conn)
			}
			if err == nil && proxyAuditDue(sess.OwnerKey()+"|"+clusterName+"|"+namespace+"/"+pod+"|"+strconv.Itoa(port)) {
				h.auditLog(r, "portforward", namespace, pod, "port", port, "scheme", scheme)
			}
			return conn, err
		},
		DisableKeepAlives:     true,
		ResponseHeaderTimeout: proxyResponseTimeout,
		// Pods commonly serve self-signed certificates. The hop to the pod is
		// already inside the authenticated Kubernetes tunnel, so there is no
		// meaningful chain to verify here.
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, // #nosec G402 -- pods serve self-signed certs; the connection is a tunnel through the Kubernetes API
	}

	proxy := &httputil.ReverseProxy{
		// ReverseProxy sends every 1xx of the pod on to the browser, with its headers as they are and past
		// ModifyResponse, then clears the response's headers, Vinaire's own among them. It does so from an httptrace
		// hook it adds to the request's context; a second hook would only run beside it. So the transport gets the
		// context from before the hook (Roadmap Phase 168).
		Transport: roundTripper(func(req *http.Request) (*http.Response, error) {
			return transport.RoundTrip(req.WithContext(ctx))
		}),
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL.Scheme = scheme
			pr.Out.URL.Host = hostHeader
			pr.Out.URL.Path = t.path
			pr.Out.URL.RawPath = t.rawPath
			pr.Out.Host = hostHeader
			if hosted {
				hostedRequest(pr, t.publicHost)
				return
			}
			pr.Out.Header.Del("Cookie")
			pr.Out.Header.Del("Authorization")
			pr.Out.Header.Set("X-Forwarded-Prefix", t.prefix)
		},
		ModifyResponse: func(resp *http.Response) error {
			fromPod = true
			resp.Header.Del(allowCredentials)
			resp.Header.Del(clearSiteData)
			if hosted {
				hostedResponse(resp)
				if loc := resp.Header.Get("Location"); loc != "" {
					resp.Header.Set("Location", rewriteProxyLocation(loc, "", hostHeader))
				}
				return nil
			}
			resp.Header.Del("Set-Cookie")
			// Added, not replaced: a CSP the app sets itself stays enforced too.
			resp.Header.Add("Content-Security-Policy", "sandbox allow-scripts allow-forms allow-popups allow-modals allow-downloads")
			resp.Header.Set("X-Content-Type-Options", "nosniff")
			resp.Header.Set("Referrer-Policy", "no-referrer")
			if loc := resp.Header.Get("Location"); loc != "" {
				resp.Header.Set("Location", rewriteProxyLocation(loc, t.prefix, hostHeader))
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			answeredHere = true
			status, msg := classifyProxyError(err, namespace, pod, port)
			why := endedBy()
			if why != "" {
				w.Header().Set("Connection", "close") // the deadlines the cut set stay on the connection
			}
			switch why {
			case "":
			case guardSessionEnded:
				status, msg = http.StatusUnauthorized, "the session ended"
			case guardRightsRevoked:
				status, msg = http.StatusForbidden, "Not allowed — the right to forward this pod's port was taken away"
			case guardRightsUnverifiable:
				status, msg = http.StatusBadGateway, "the cluster could not confirm the right to forward this pod's port"
			default:
				status, msg = http.StatusBadGateway, "the cluster was removed or its credentials were replaced"
			}
			slog.Warn("portforward proxy request failed", "namespace", namespace, "pod", pod, "port", port, "error", err)
			http.Error(w, msg, status)
		},
	}
	proxy.ServeHTTP(out, r)
	out.dropPodHeaders() // the trailers are sent after this returns
}

type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

// podConns are the connections one request opened into the pod. The transport dials on its own goroutine, so one
// may arrive after the request is over.
type podConns struct {
	mu    sync.Mutex
	conns []net.Conn
	over  bool
}

func (p *podConns) add(c net.Conn) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.over {
		_ = c.Close()
		return
	}
	p.conns = append(p.conns, c)
}

func (p *podConns) closeAll() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.over = true
	for _, c := range p.conns {
		_ = c.Close()
	}
}

// cutAnswerGrace is what is left to say why, before a client that does not read is given up on.
const cutAnswerGrace = 5 * time.Second

// cuttable is a response that can be ended from outside the goroutine serving it. Cancelling the context closes the
// way into the pod; it does not close a connection taken over for an upgrade (httputil.ReverseProxy then waits for
// the client to hang up), nor wake a write to a client that stopped reading or a read of an upload that stalled.
type cuttable struct {
	http.ResponseWriter
	ownCredentials []string // Allow-Credentials as Vinaire itself set it, before the pod was asked

	mu         sync.Mutex
	conn       net.Conn // set once the connection is taken over
	over, done bool     // cut; the handler has returned
}

// dropPodHeaders leaves Allow-Credentials as Vinaire set it and no Clear-Site-Data, among the headers and the trailers.
func (c *cuttable) dropPodHeaders() {
	h := c.Header()
	delete(h, http.TrailerPrefix+clearSiteData)
	delete(h, clearSiteData)
	delete(h, http.TrailerPrefix+allowCredentials) // not Del: ':' is no header character
	if c.ownCredentials == nil {
		h.Del(allowCredentials)
		return
	}
	h[allowCredentials] = c.ownCredentials
}

// Unwrap lets http.ResponseController reach the writer underneath (to flush).
func (c *cuttable) Unwrap() http.ResponseWriter { return c.ResponseWriter }

func (c *cuttable) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	conn, brw, err := http.NewResponseController(c.ResponseWriter).Hijack()
	c.mu.Lock()
	defer c.mu.Unlock()
	if err == nil {
		c.conn = conn
		if c.over {
			_ = conn.Close()
		}
	}
	return conn, brw, err
}

func (c *cuttable) cut() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.over = true
	switch {
	case c.conn != nil:
		_ = c.conn.Close()
	case !c.done:
		rc := http.NewResponseController(c.ResponseWriter)
		// a writer with no deadlines has no connection that could be holding the handler
		_ = rc.SetReadDeadline(time.Now())
		_ = rc.SetWriteDeadline(time.Now().Add(cutAnswerGrace))
	}
}

// finish says the handler is returning: the response is not to be touched after it.
func (c *cuttable) finish() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.done = true
}

func (c *cuttable) taken() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.conn != nil
}

// rewriteProxyLocation keeps a redirect inside the proxy: a root-relative
// Location, or an absolute one pointing back at the pod, gets the proxy
// prefix; anything else (a genuinely external URL) is left alone.
func rewriteProxyLocation(loc, prefix, host string) string {
	if strings.HasPrefix(loc, "/") && !strings.HasPrefix(loc, "//") {
		return prefix + loc
	}
	if u, err := url.Parse(loc); err == nil && u.Host == host {
		return prefix + u.RequestURI()
	}
	return loc
}

func classifyProxyError(err error, namespace, pod string, port int) (int, string) {
	var statusErr *apierrors.StatusError
	switch {
	case errors.As(err, &statusErr) && apierrors.IsForbidden(err):
		return http.StatusForbidden, "Not allowed — " + statusErr.Status().Message
	case errors.As(err, &statusErr) && apierrors.IsNotFound(err):
		return http.StatusNotFound, fmt.Sprintf("pod %s/%s not found", namespace, pod)
	}
	msg := strings.ToLower(err.Error())
	switch {
	case strings.Contains(msg, "forbidden"):
		return http.StatusForbidden, "Not allowed — " + err.Error()
	case strings.Contains(msg, "not found"):
		return http.StatusNotFound, fmt.Sprintf("pod %s/%s not found", namespace, pod)
	case strings.Contains(msg, "connection refused"):
		return http.StatusBadGateway, fmt.Sprintf("nothing is listening on port %d inside pod %s/%s", port, namespace, pod)
	case errors.Is(err, context.Canceled):
		return 499, "client closed the request"
	}
	return http.StatusBadGateway, "proxy error: " + err.Error()
}
