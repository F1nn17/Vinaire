package api

import (
	"net/http"
	"strings"

	"k8s.io/apimachinery/pkg/runtime/schema"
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

// Search handles GET /api/v1/search?q=... — a substring match on name
// across every already-implemented, browsable resource kind. The names are
// listed as the caller, kind by kind until the limit is reached, and may be
// up to searchCacheTTL old (see searchcache.go). A kind the caller may not
// list is skipped.
func (h *Handler) Search(w http.ResponseWriter, r *http.Request) {
	entry, cfg, ok := h.resolveRESTConfig(w, r)
	if !ok {
		return
	}

	query := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
	results := make([]SearchResult, 0, searchResultLimit)
	if query == "" {
		respondJSON(w, results)
		return
	}

	for _, k := range searchKinds {
		names, err := h.search.names(r.Context(), entry, cfg, k.gvr)
		if err != nil {
			if r.Context().Err() != nil {
				return
			}
			continue
		}
		for _, o := range names {
			if !strings.Contains(strings.ToLower(o.name), query) {
				continue
			}
			results = append(results, SearchResult{Kind: k.kind, Name: o.name, Namespace: o.namespace, Href: k.href(o.namespace, o.name)})
			if len(results) >= searchResultLimit {
				respondJSON(w, results)
				return
			}
		}
	}

	respondJSON(w, results)
}
