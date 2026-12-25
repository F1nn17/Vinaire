package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/f1nn17/vinaire/backend/internal/authn"
	"github.com/f1nn17/vinaire/backend/internal/clusters"
	"github.com/f1nn17/vinaire/backend/internal/safego"
)

// searchResultLimit caps the total number of results across every resource
// kind, so a broad/common substring (e.g. a single letter) on a large
// cluster doesn't return an unbounded list.
const searchResultLimit = 50

// SearchResult matches the frontend's SearchResult type — a resource kind
// tag plus enough to render a row and navigate to it. Href points at the
// resource's own detail page when one exists; for kinds without a
// per-object detail page (ConfigMaps, Secrets, Ingresses) it points at
// their list page instead.
type SearchResult struct {
	Kind      string `json:"kind"`
	Name      string `json:"name"`
	Namespace string `json:"namespace"`
	Href      string `json:"href"`
}

// searchKinds is what the search box looks through, in the order results are given. href builds the link to a
// result: its own detail page where one exists, its list page otherwise.
var searchKinds = []struct {
	kind string
	gvr  schema.GroupVersionResource
	href func(namespace, name string) string
}{
	{"Pod", schema.GroupVersionResource{Version: "v1", Resource: "pods"}, detailPage("/workloads/pods/detail")},
	{"Deployment", schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "deployments"}, detailPage("/workloads/deployments/detail")},
	{"StatefulSet", schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "statefulsets"}, detailPage("/workloads/statefulsets/detail")},
	{"DaemonSet", schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "daemonsets"}, detailPage("/workloads/daemonsets/detail")},
	{"Job", schema.GroupVersionResource{Group: "batch", Version: "v1", Resource: "jobs"}, detailPage("/workloads/jobs/detail")},
	{"Node", schema.GroupVersionResource{Version: "v1", Resource: "nodes"}, func(_, name string) string { return "/nodes/detail?name=" + name }},
	{"PVC", schema.GroupVersionResource{Version: "v1", Resource: "persistentvolumeclaims"}, detailPage("/storage/pvcs/detail")},
	{"ConfigMap", schema.GroupVersionResource{Version: "v1", Resource: "configmaps"}, listPage("/configmaps")},
	{"Secret", schema.GroupVersionResource{Version: "v1", Resource: "secrets"}, listPage("/secrets")},
	{"Ingress", schema.GroupVersionResource{Group: "networking.k8s.io", Version: "v1", Resource: "ingresses"}, listPage("/network")},
}

func detailPage(base string) func(string, string) string {
	return func(namespace, name string) string { return detailHref(base, namespace, name) }
}

func listPage(page string) func(string, string) string {
	return func(string, string) string { return page }
}

// searchLater is the kinds no informer holds, which are always listed as the caller. They come last in searchKinds,
// so when the kinds served from the cache already fill the answer, their lists aren't needed and aren't made.
var searchLater = map[string]bool{"persistentvolumeclaims": true, "configmaps": true, "secrets": true, "ingresses": true}

// searchBudget is how long a search waits for its kinds. What isn't there by then is named to the caller (the
// header searchSkippedHeader) instead of making them wait; its list goes on and is in the cache for the next one.
const searchBudget = 2500 * time.Millisecond

// searchSkippedHeader carries the kinds a search did not get to look through, comma separated.
const searchSkippedHeader = "X-Search-Skipped"

// kindResult is one kind's matches. err means the kind wasn't searched; refuse that the request must be refused.
type kindResult struct {
	matches []objectName
	err     error
	refuse  bool
}

// Search handles GET /api/v1/search?q=... — a substring match on name
// across every already-implemented, browsable resource kind, in the order of
// searchKinds, up to the limit. A kind the caller may not list is skipped;
// one that couldn't be searched in time is named in searchSkippedHeader.
//
// Once the kinds earlier in the order fill the limit, the answer is given at
// once. The kinds of searchLater aren't asked for until those served from the
// cache have answered, and not at all if these fill the limit by themselves.
// A request that stops waiting for a question doesn't cancel it: the access
// reviews and the lists are shared (singleflight) and run on a context of
// their own, so nobody is ever handed the error of somebody else's departure.
//
// The names of the watched kinds (pods, deployments, statefulsets,
// daemonsets, jobs, nodes) come from the live stream's informers after the
// cluster says the caller may list that kind (owner's decision of
// 2026-12-25; the same rules as the pod lists, podlist.go, and each held by
// a test in searchinformer_test.go). Everything else, and whatever can't be
// served that way, is listed as the caller and may be up to searchCacheTTL
// old (searchcache.go).
func (h *Handler) Search(w http.ResponseWriter, r *http.Request) {
	entry, cfg, cs, ok := h.resolveClusterConfig(w, r)
	if !ok {
		return
	}

	query := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
	results := make([]SearchResult, 0, searchResultLimit)
	if query == "" {
		respondJSON(w, results)
		return
	}
	match := func(name string) bool { return strings.Contains(strings.ToLower(name), query) }
	who := ""
	if sess, ok := authn.FromContext(r.Context()); ok {
		who = sess.OwnerKey()
	}

	budget := h.searchBudget
	if budget == 0 {
		budget = searchBudget
	}
	ctx, cancel := context.WithTimeout(r.Context(), budget)
	defer cancel()

	// side by side, so that a slow kind doesn't keep the ones after it from being searched
	found := make([]chan kindResult, len(searchKinds))
	for i := range found {
		found[i] = make(chan kindResult, 1)
	}
	// a panic in one kind's question leaves that kind unsearched and the others as they are
	ask := func(i int) (res kindResult) {
		defer func() {
			if v := recover(); v != nil {
				res = kindResult{err: safego.Report(safego.Search, v)}
			}
		}()
		return h.searchKind(ctx, who, entry, cfg, cs, searchKinds[i].gvr, match)
	}
	// what the cache serves is waited for before the lists of searchLater are made
	var cached sync.WaitGroup
	var cachedMatches atomic.Int64
	var cachedRefusal atomic.Bool
	names := entry.NameCache()
	for i, k := range searchKinds {
		switch {
		case searchLater[k.gvr.Resource]:
		case names != nil && names.Usable(k.gvr):
			cached.Add(1)
			go func() {
				defer cached.Done()
				res := ask(i)
				cachedMatches.Add(int64(len(res.matches)))
				if res.refuse {
					cachedRefusal.Store(true)
				}
				found[i] <- res
			}()
		default:
			go func() { found[i] <- ask(i) }()
		}
	}
	go func() {
		cached.Wait()
		// not needed: the answer is full or refused already, or has been given. Past the budget they are still asked
		// for, so that the next search finds them
		unneeded := cachedMatches.Load() >= searchResultLimit || cachedRefusal.Load() || errors.Is(ctx.Err(), context.Canceled)
		for i, k := range searchKinds {
			switch {
			case !searchLater[k.gvr.Resource]:
			case unneeded:
				found[i] <- kindResult{}
			default:
				go func() { found[i] <- ask(i) }()
			}
		}
	}()

	// after a refusal every kind is still waited for: a refused request leaves no question of its own behind
	var skipped []string
	var refused error
	for i, k := range searchKinds {
		if refused == nil && len(results) >= searchResultLimit {
			break
		}
		res := <-found[i]
		if res.refuse {
			refused = res.err
		}
		if refused != nil {
			continue
		}
		if res.err != nil {
			// not allowed, or a kind this cluster doesn't have: there is nothing of it for this person to find
			if !apierrors.IsForbidden(res.err) && !apierrors.IsUnauthorized(res.err) && !apierrors.IsNotFound(res.err) {
				skipped = append(skipped, k.kind)
				if h.SearchUnsearched != nil {
					h.SearchUnsearched(k.kind)
				}
			}
			continue
		}
		for _, o := range res.matches[:min(len(res.matches), searchResultLimit-len(results))] {
			results = append(results, SearchResult{Kind: k.kind, Name: o.name, Namespace: o.namespace, Href: k.href(o.namespace, o.name)})
		}
	}

	if r.Context().Err() != nil {
		return
	}
	if refused != nil {
		respondK8sError(w, refused)
		return
	}
	if len(skipped) > 0 {
		w.Header().Set(searchSkippedHeader, strings.Join(skipped, ","))
	}
	respondJSON(w, results)
}

// SearchKindNames lists the kinds the search looks through: the only values its metrics' kind label can have.
func SearchKindNames() []string {
	names := make([]string, len(searchKinds))
	for i, k := range searchKinds {
		names[i] = k.kind
	}
	return names
}

// SetSearchObservers connects the search's figures to the metrics. Call it before serving.
func (h *Handler) SetSearchObservers(waited func(limit string, d time.Duration), unsearched func(kind string)) {
	h.search.waited, h.SearchUnsearched = waited, unsearched
}

// searchKind finds gvr's objects whose name match accepts, as the caller may see them.
func (h *Handler) searchKind(ctx context.Context, who string, entry *clusters.Entry, cfg *rest.Config, cs *kubernetes.Clientset, gvr schema.GroupVersionResource, match func(string) bool) kindResult {
	if c := entry.NameCache(); c != nil && c.Usable(gvr) {
		allowed, err := h.listAccess.mayList(ctx, entry, cfg, cs, gvr, "")
		if err != nil {
			// out of time: the kind isn't searched. An error of the question itself refuses the request
			return kindResult{err: err, refuse: ctx.Err() == nil && !errors.Is(err, safego.ErrPanicked)}
		}
		if allowed {
			if keys, ok := c.Keys(gvr, match); ok {
				matches := make([]objectName, min(len(keys), searchResultLimit))
				for i := range matches {
					namespace, name, namespaced := strings.Cut(keys[i], "/")
					if !namespaced {
						namespace, name = "", keys[i]
					}
					matches[i] = objectName{namespace, name}
				}
				return kindResult{matches: matches}
			}
		}
	}
	names, err := h.search.names(ctx, who, entry, cfg, gvr)
	if err != nil {
		return kindResult{err: err}
	}
	var matches []objectName
	for _, o := range names {
		if match(o.name) {
			matches = append(matches, o)
			if len(matches) >= searchResultLimit {
				break
			}
		}
	}
	return kindResult{matches: matches}
}
