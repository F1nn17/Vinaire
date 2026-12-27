package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httputil"
	"strconv"
	"strings"
	"time"

	authzv1 "k8s.io/api/authorization/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/f1nn17/vinaire/backend/internal/authn"
	"github.com/f1nn17/vinaire/backend/internal/clusters"
	"github.com/f1nn17/vinaire/backend/internal/forwardhost"
)

// Roadmap Phase 170 (docs/adr/port-forward-hosts.md): a forwarded app on a host of its own, so that its own cookies,
// fetches and WebSockets work. Off unless PORTFORWARD_DOMAIN names a wildcard domain.
//
//	main host:  POST /api/v1/port-forwards          (session, Origin-checked)  -> the app's address and a single-use code
//	app's host: POST /_vinaire/handoff              code in the body          -> the app's own __Host- cookie
//	app's host: everything else                     that cookie               -> the pod, through proxyToPod
//
// The app's page is not trusted: it is not sandboxed, but it is another origin than Vinaire, it never sees the Vinaire
// session, and another origin may only take a person to it.

const (
	forwardCodeTTL = time.Minute
	forwardBodyMax = 4 << 10
	// forwardReviewTimeout bounds the question whether the caller may forward the port.
	forwardReviewTimeout = 5 * time.Second
)

// forwardValueLength is the length of a code or a grant (authn.NewSessionID: 256 bits, base64url).
const forwardValueLength = 43

func (h *Handler) forwardStore() (authn.ForwardStore, bool) {
	if !h.ForwardHosts.Enabled() || h.Auth.Mode == authn.ModeDisabled || !h.Auth.CookieSecure {
		return nil, false
	}
	s, ok := h.Auth.Sessions.(authn.ForwardStore)
	return s, ok
}

// PortForwardHosts handles GET /api/v1/port-forwards: which of the two ways the UI opens a port.
func (h *Handler) PortForwardHosts(w http.ResponseWriter, _ *http.Request) {
	_, on := h.forwardStore()
	writeForwardJSON(w, map[string]any{"separateHosts": on})
}

func writeForwardJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// OpenPortForward handles POST /api/v1/port-forwards: names the app's host and issues the code the browser posts to it.
// The pod is not dialled here; the app's host asks the API server on every connection, as the caller.
func (h *Handler) OpenPortForward(w http.ResponseWriter, r *http.Request) {
	store, on := h.forwardStore()
	if !on {
		http.Error(w, "forwarded apps have no hosts of their own here (PORTFORWARD_DOMAIN is not set)", http.StatusNotFound)
		return
	}
	// the code is only good from the origin that asked for it
	origin := r.Header.Get("Origin")
	if !strings.HasPrefix(origin, "https://") {
		http.Error(w, "opening a forwarded app needs Vinaire itself to be open over https", http.StatusBadRequest)
		return
	}
	var req struct {
		Namespace string `json:"namespace"`
		Pod       string `json:"pod"`
		Port      int    `json:"port"`
		HTTPS     bool   `json:"https"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, forwardBodyMax)).Decode(&req); err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}
	if !k8sNameRe.MatchString(req.Namespace) || !k8sNameRe.MatchString(req.Pod) || len(req.Namespace) > 63 || len(req.Pod) > 253 || req.Port < 1 || req.Port > 65535 {
		http.Error(w, "invalid namespace, pod or port", http.StatusBadRequest)
		return
	}
	sess, ok := authn.FromContext(r.Context())
	if !ok || sess.ID == "" {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	entry, ok := h.forwardCluster(r.Header.Get(clusterHeader))
	if !ok {
		http.Error(w, "unknown cluster", http.StatusBadRequest)
		return
	}
	token, err := h.Auth.TokenForCluster(sess, entry.Name)
	if err != nil {
		http.Error(w, "this session is signed in to another cluster — sign in to this cluster to use it", http.StatusForbidden)
		return
	}
	// Nothing is kept for somebody who could not use it (Roadmap Phase 174): the same question, asked as the caller, that
	// the proxy's guard asks of an open connection, and no more than the dial into the pod needs.
	client, err := entry.ClientsetForToken(token)
	if err != nil {
		slog.Warn("port-forward: couldn't build the caller's client", "error", err)
		http.Error(w, "port forwarding is not available right now", http.StatusServiceUnavailable)
		return
	}
	allowed, err := mayForwardPort(r.Context(), client, req.Namespace, req.Pod)
	if err != nil {
		slog.Warn("port-forward: couldn't check the caller's right", "error", err)
		http.Error(w, "couldn't check your right to forward a port of this pod — try again shortly", http.StatusServiceUnavailable)
		return
	}
	if !allowed {
		http.Error(w, "you may not forward a port of this pod (create pods/portforward)", http.StatusForbidden)
		return
	}
	scheme := "http"
	if req.HTTPS {
		scheme = "https"
	}
	key, err := store.ForwardKey()
	if err != nil {
		http.Error(w, "port forwarding is not available right now", http.StatusServiceUnavailable)
		return
	}
	// one host per person and target: the same app keeps its own storage, two people on one browser do not share it
	label := forwardhost.Label(key, sess.OwnerKey(), entry.Name, req.Namespace, req.Pod, scheme, strconv.Itoa(req.Port))
	code, now := authn.NewSessionID(), time.Now()
	err = store.PutCode(code, authn.Forward{Session: sess.ID, Owner: sess.OwnerKey(), Label: label, Cluster: entry.Name, Namespace: req.Namespace, Pod: req.Pod,
		Scheme: scheme, Port: req.Port, Origin: origin, Issued: now, Expires: now.Add(forwardCodeTTL)})
	if err != nil {
		forwardStoreError(w, err)
		return
	}
	h.auditLog(r, "portforward-open", req.Namespace, req.Pod, "port", req.Port, "scheme", scheme)
	writeForwardJSON(w, map[string]any{"url": h.ForwardHosts.Origin(label) + forwardhost.HandoffPath, "code": code})
}

// mayForwardPort asks the cluster, as client's identity, whether it may `create pods/portforward` on this pod. "Not
// allowed" together with an evaluation error and no denial is an authorizer that could not decide, not a "no".
func mayForwardPort(ctx context.Context, client kubernetes.Interface, namespace, pod string) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, forwardReviewTimeout)
	defer cancel()
	res, err := client.AuthorizationV1().SelfSubjectAccessReviews().Create(ctx, &authzv1.SelfSubjectAccessReview{
		Spec: authzv1.SelfSubjectAccessReviewSpec{ResourceAttributes: &authzv1.ResourceAttributes{
			Verb: "create", Resource: "pods", Subresource: "portforward", Namespace: namespace, Name: pod}},
	}, metav1.CreateOptions{})
	if err != nil {
		return false, err
	}
	s := res.Status
	if !s.Allowed && !s.Denied && s.EvaluationError != "" {
		return false, errors.New("the cluster could not evaluate the right: " + s.EvaluationError)
	}
	return s.Allowed, nil
}

func forwardStoreError(w http.ResponseWriter, err error) {
	if errors.Is(err, authn.ErrTooManyForwards) {
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	http.Error(w, "port forwarding is not available right now", http.StatusServiceUnavailable)
}

func (h *Handler) forwardCluster(name string) (*clusters.Entry, bool) {
	entry, ok := h.Clusters.Resolve(name)
	return entry, ok && entry != nil
}

// ServePortForwardHost answers every request whose Host is under the forwarded apps' domain, and nothing else of
// Vinaire is reachable there: the router hands such a request here before its own routes (router.go). label is "" for a
// name under the domain that is no app's host.
func (h *Handler) ServePortForwardHost(w http.ResponseWriter, r *http.Request, label string) {
	store, on := h.forwardStore()
	if !on || label == "" {
		http.NotFound(w, r)
		return
	}
	if r.URL.Path == forwardhost.HandoffPath {
		h.forwardHandoff(w, r, store, label)
		return
	}
	// a service worker would stand between the browser and the next handoff, and outlive the session
	if r.Header.Get("Service-Worker") != "" {
		http.Error(w, "service workers are not available to forwarded apps", http.StatusForbidden)
		return
	}
	if !forwardhost.RequestAllowed(r, h.ForwardHosts.Origin(label)) {
		http.Error(w, "cross-site request refused", http.StatusForbidden)
		return
	}
	cookies := r.CookiesNamed(forwardhost.CookieName)
	var grant authn.Forward
	ok := false
	if len(cookies) == 1 && len(cookies[0].Value) == forwardValueLength {
		grant, ok = store.Grant(cookies[0].Value)
	}
	var sess *authn.Session
	if ok && grant.Label == label {
		sess, ok = h.Auth.SessionByID(r.Context(), grant.Session)
	} else {
		ok = false
	}
	if !ok {
		http.Error(w, "this address is opened from Vinaire: use Forward port on the pod again", http.StatusUnauthorized)
		return
	}
	r = r.WithContext(authn.WithSession(r.Context(), sess))
	entry, found := h.Clusters.Get(grant.Cluster)
	h.proxyToPod(w, r, proxyTarget{cluster: grant.Cluster, entry: entry, found: found, sess: sess, authed: true,
		namespace: grant.Namespace, pod: grant.Pod, scheme: grant.Scheme, port: grant.Port,
		path: r.URL.Path, rawPath: r.URL.RawPath, publicHost: h.ForwardHosts.Host(label)})
}

// forwardHandoff redeems a code for the app's host's cookie. The code arrives in the body of a form the main host's own
// page submits, never in a URL; its Origin must be the one that asked for the code, so that no other page can sign a
// person's browser in to a session of its own choosing.
func (h *Handler) forwardHandoff(w http.ResponseWriter, r *http.Request, store authn.ForwardStore, label string) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Strict-Transport-Security", appHSTS)
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	refuse := func() {
		http.Error(w, "this link is no longer valid: use Forward port on the pod again", http.StatusForbidden)
	}
	r.Body = http.MaxBytesReader(w, r.Body, forwardBodyMax)
	if err := r.ParseForm(); err != nil {
		refuse()
		return
	}
	code := r.PostForm.Get("code")
	if len(code) != forwardValueLength {
		refuse()
		return
	}
	// looked at before it is spent: a wrong host or origin costs the person nothing
	f, ok := store.Code(code)
	if !ok || f.Label != label || r.Header.Get("Origin") != f.Origin {
		refuse()
		return
	}
	f, ok = store.TakeCode(code)
	if !ok || f.Label != label {
		refuse()
		return
	}
	sess, ok := h.Auth.SessionByID(r.Context(), f.Session)
	if !ok {
		refuse()
		return
	}
	token, now := authn.NewSessionID(), time.Now()
	f.Origin, f.Issued, f.Expires = "", now, sess.ExpiresAt
	if err := store.PutGrant(token, f); err != nil {
		forwardStoreError(w, err)
		return
	}
	// Lax, not Strict: a link to the app from elsewhere keeps working; another origin can only navigate there
	http.SetCookie(w, &http.Cookie{Name: forwardhost.CookieName, Value: token, Path: "/", Secure: true, HttpOnly: true,
		SameSite: http.SameSiteLaxMode, Expires: sess.ExpiresAt})
	h.auditLog(r.WithContext(authn.WithSession(r.Context(), sess)), "portforward-signin", f.Namespace, f.Pod, "port", f.Port)
	slog.Debug("port-forward host signed in", "namespace", f.Namespace, "pod", f.Pod, "port", f.Port)
	// Not a redirect: a browser holds every redirect of a form's submission to the CSP form-action of the page that
	// submitted it, so an app that sends people on to its own identity provider would be blocked. This page starts a new
	// navigation, from the app's own origin.
	w.Header().Set("Content-Security-Policy", "default-src 'none'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = io.WriteString(w, forwardSignedInPage)
}

// forwardSignedInPage takes the browser on to the app. It carries nothing of the request.
const forwardSignedInPage = `<!doctype html><meta charset="utf-8"><meta http-equiv="refresh" content="0;url=/"><a href="/">Continue</a>`

// hostedRequest is what the pod is told on an app's own host: the app's cookies and Authorization, the public name it
// is reached by (so that its own Origin check of a WebSocket holds), and nothing of Vinaire's.
func hostedRequest(pr *httputil.ProxyRequest, publicHost string) {
	pr.Out.Host = publicHost
	if cookie := forwardhost.FilterCookieHeader(pr.In.Header.Values("Cookie")); cookie != "" {
		pr.Out.Header.Set("Cookie", cookie)
	} else {
		pr.Out.Header.Del("Cookie")
	}
	pr.Out.Header.Set("X-Forwarded-Host", publicHost)
	pr.Out.Header.Set("X-Forwarded-Proto", "https")
}

// hostedResponse keeps the app's cookies on its own host.
func hostedResponse(resp *http.Response) {
	lines := resp.Header.Values("Set-Cookie")
	resp.Header.Del("Set-Cookie")
	for _, line := range lines {
		if kept, ok := forwardhost.FilterSetCookie(line); ok {
			resp.Header.Add("Set-Cookie", kept)
		}
	}
	// an app's host is https only; its subdomains are not Vinaire's to speak for
	resp.Header.Set("Strict-Transport-Security", appHSTS)
}

const appHSTS = "max-age=31536000"
