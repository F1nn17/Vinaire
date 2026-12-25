package api

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/rest"

	"github.com/f1nn17/vinaire/backend/internal/clusters"
	"github.com/f1nn17/vinaire/backend/internal/stream"
)

// The same properties the pod lists have (podlist_test.go), for the search's use of the informers (owner's decision
// of 2026-12-25).

// searchedKinds is every resource the search looks through: its API group, kind and whether it has a namespace.
var searchedKinds = map[string]struct {
	group, kind string
	namespaced  bool
}{
	"pods": {"", "Pod", true}, "deployments": {"apps", "Deployment", true}, "statefulsets": {"apps", "StatefulSet", true},
	"daemonsets": {"apps", "DaemonSet", true}, "jobs": {"batch", "Job", true}, "nodes": {"", "Node", false},
	"persistentvolumeclaims": {"", "PersistentVolumeClaim", true}, "configmaps": {"", "ConfigMap", true},
	"secrets": {"", "Secret", true}, "ingresses": {"networking.k8s.io", "Ingress", true},
}

var watchedKinds = []string{"daemonsets", "deployments", "jobs", "nodes", "pods", "statefulsets"}

// searchAPI is an API server with two objects of every kind and per-token, per-resource cluster-wide rights.
type searchAPI struct {
	mu        sync.Mutex
	prefix    string
	rights    map[string]map[string]bool
	asked     map[string]int // "token verb resource" -> requests; verb is GET, WATCH or REVIEW
	reviewErr bool
	hang      map[string]bool // resources whose metadata list never answers
	stop      chan struct{}
	many      map[string]int           // resources with this many objects instead of two
	hold      map[string]chan struct{} // "resource" (its list) or "review resource": answered once closed
}

func allRights() map[string]bool {
	m := map[string]bool{}
	for r := range searchedKinds {
		m[r] = true
	}
	return m
}

func newSearchAPI(t *testing.T, prefix string) (*searchAPI, *clusters.Entry) {
	t.Helper()
	f := &searchAPI{prefix: prefix, asked: map[string]int{}, hang: map[string]bool{}, stop: make(chan struct{}),
		many: map[string]int{}, hold: map[string]chan struct{}{},
		rights: map[string]map[string]bool{vinairesOwn: allRights(), "alice": allRights(), "bob": {"pods": true, "configmaps": true}}}
	srv := httptest.NewTLSServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(f.stop) }) // runs first: ends the watches
	entry, err := clusters.EntryFromRESTConfig("home", &rest.Config{Host: srv.URL, BearerToken: vinairesOwn, TLSClientConfig: rest.TLSClientConfig{Insecure: true},
		ContentConfig: rest.ContentConfig{ContentType: "application/json"}}, "")
	if err != nil {
		t.Fatal(err)
	}
	return f, entry
}

func (f *searchAPI) objects(resource string) []map[string]any {
	k := searchedKinds[resource]
	version := "v1"
	if k.group != "" {
		version = k.group + "/v1"
	}
	var out []map[string]any
	// "a-b/..." sorts before "a/..." in the API server's key order
	namespaces := []string{"a-b", "a"}
	for i := range f.many[resource] - len(namespaces) {
		namespaces = append(namespaces, fmt.Sprintf("b%03d", i))
	}
	for _, ns := range namespaces {
		meta := map[string]any{"name": f.prefix + "x-" + resource + "-" + ns, "resourceVersion": "7"}
		if k.namespaced {
			meta["namespace"] = ns
		}
		out = append(out, map[string]any{"kind": k.kind, "apiVersion": version, "metadata": meta})
	}
	if !k.namespaced { // cluster-scoped: in name order
		slices.Reverse(out)
	}
	return out
}

func (f *searchAPI) serve(w http.ResponseWriter, r *http.Request) {
	token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	resource := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
	watching := r.URL.Query().Get("watch") == "true"
	w.Header().Set("Content-Type", "application/json")

	f.mu.Lock()
	if resource == "selfsubjectaccessreviews" {
		var review struct {
			Spec struct {
				ResourceAttributes struct{ Verb, Resource, Group, Namespace string }
			}
		}
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &review)
		a := review.Spec.ResourceAttributes
		f.asked[token+" REVIEW "+a.Resource]++
		if held := f.hold["review "+a.Resource]; held != nil {
			f.mu.Unlock()
			select {
			case <-held:
			case <-r.Context().Done():
				return
			case <-f.stop:
				return
			}
			f.mu.Lock()
		}
		defer f.mu.Unlock()
		if f.reviewErr {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		allowed := a.Verb == "list" && a.Namespace == "" && a.Group == searchedKinds[a.Resource].group && f.rights[token][a.Resource]
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"kind": "SelfSubjectAccessReview", "apiVersion": "authorization.k8s.io/v1",
			"status": map[string]any{"allowed": allowed}})
		return
	}
	verb := r.Method
	if watching {
		verb = "WATCH"
	}
	f.asked[token+" "+verb+" "+resource]++
	may, hang, held := f.rights[token][resource], f.hang[resource], f.hold[resource]
	items := f.objects(resource)
	f.mu.Unlock()

	if !may {
		forbid(w, resource+` is forbidden: User "`+token+`" cannot list resource "`+resource+`"`)
		return
	}
	k := searchedKinds[resource]
	version := "v1"
	if k.group != "" {
		version = k.group + "/v1"
	}
	if watching {
		if r.URL.Query().Get("sendInitialEvents") == "true" {
			enc := json.NewEncoder(w)
			for _, o := range items {
				_ = enc.Encode(map[string]any{"type": "ADDED", "object": o})
			}
			_ = enc.Encode(map[string]any{"type": "BOOKMARK", "object": map[string]any{"kind": k.kind, "apiVersion": version,
				"metadata": map[string]any{"resourceVersion": "9", "annotations": map[string]string{metav1.InitialEventsAnnotationKey: "true"}}}})
		}
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
		case <-f.stop:
		}
		return
	}
	listKind := k.kind + "List"
	if strings.Contains(r.Header.Get("Accept"), "PartialObjectMetadata") {
		if hang {
			select {
			case <-r.Context().Done():
			case <-f.stop:
			}
			return
		}
		if held != nil {
			select {
			case <-held:
			case <-r.Context().Done():
				return
			case <-f.stop:
				return
			}
		}
		listKind, version = "PartialObjectMetadataList", "meta.k8s.io/v1"
		for _, o := range items {
			o["kind"], o["apiVersion"] = "PartialObjectMetadata", version
		}
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"kind": listKind, "apiVersion": version,
		"metadata": map[string]any{"resourceVersion": "9"}, "items": items})
}

func (f *searchAPI) count(key string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.asked[key]
}

// listsBy counts token's own lists of the watched kinds.
func (f *searchAPI) listsBy(token string) (n int) {
	for _, r := range watchedKinds {
		n += f.count(token + " GET " + r)
	}
	return n
}

func (f *searchAPI) set(change func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change()
}

func (p podHarness) searchFor(token, cluster string) (int, string, string) {
	r := httptest.NewRequest(http.MethodGet, "/api/v1/search?q=x-", nil)
	r.AddCookie(&http.Cookie{Name: "vinaire_session", Value: "s-" + token})
	if cluster != "" {
		r.Header.Set(clusterHeader, cluster)
	}
	w := httptest.NewRecorder()
	p.mgr.Middleware(http.HandlerFunc(p.h.Search)).ServeHTTP(w, r)
	return w.Code, w.Body.String(), w.Header().Get(searchSkippedHeader)
}

// forgetNames empties the search's cache. Under its lock: a fill that has just answered may still be returning.
func (p podHarness) forgetNames() {
	p.h.search.mu.Lock()
	defer p.h.search.mu.Unlock()
	p.h.search.entries, p.h.search.size = nil, 0
}

// startNameInformers runs the real informers for entry and waits until every watched kind can be served.
func startNameInformers(t *testing.T, entry *clusters.Entry) {
	t.Helper()
	done := make(chan struct{})
	ctx := t.Context()
	go func() { defer close(done); stream.StartWorkloadInformers(ctx, entry, stream.NewHub()) }()
	t.Cleanup(func() { <-done })
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		c := entry.NameCache()
		ready := c != nil
		for _, r := range watchedKinds {
			ready = ready && c.Usable(schema.GroupVersionResource{Group: searchedKinds[r].group, Version: "v1", Resource: r})
		}
		if ready {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the name cache never became usable")
		}
	}
}

// What comes from the informers is byte for byte what the caller's own lists give, and costs no list.
func TestSearchFromTheCacheIsWhatADirectListGives(t *testing.T) {
	f, entry := newSearchAPI(t, "")
	p := newPodHarness(t, entry)
	code, want, skipped := p.searchFor("alice", "")
	if code != http.StatusOK || skipped != "" || strings.Count(want, `"name"`) != 2*len(searchedKinds) {
		t.Fatal(code, skipped, want)
	}
	startNameInformers(t, entry)
	p.forgetNames()
	before := f.listsBy("alice")
	for range 2 {
		if code, got, _ := p.searchFor("alice", ""); code != http.StatusOK || got != want {
			t.Errorf("from the cache: %d %s\nwant %s", code, got, want)
		}
	}
	if n := f.listsBy("alice") - before; n != 0 {
		t.Errorf("alice listed watched kinds %d times although the cache is usable", n)
	}
	// the kinds that aren't watched are still alice's own lists
	for _, r := range []string{"secrets", "configmaps", "persistentvolumeclaims", "ingresses"} {
		if f.count("alice GET "+r) == 0 || f.count("alice REVIEW "+r) != 0 {
			t.Errorf("%s wasn't simply listed as alice", r)
		}
	}
}

func TestSearchFromTheCacheNeedsTheCallersOwnRight(t *testing.T) {
	f, entry := newSearchAPI(t, "")
	p := newPodHarness(t, entry)
	_, want, _ := p.searchFor("bob", "")
	startNameInformers(t, entry)
	p.forgetNames()
	for range 2 { // cold and warm
		p.searchFor("alice", "")
		code, got, skipped := p.searchFor("bob", "")
		if code != http.StatusOK || got != want || skipped != "" {
			t.Errorf("bob: %d %q %s\nwant %s", code, skipped, got, want)
		}
		if strings.Contains(got, "x-nodes") || strings.Contains(got, "x-deployments") || !strings.Contains(got, "x-pods") {
			t.Errorf("bob sees what he may not list: %s", got)
		}
	}
	// "no" is the caller's own list, so the refusal is the API server's
	if f.count("bob GET nodes") < 2 {
		t.Error("bob's refused kind wasn't asked of the API server as bob")
	}
}

func TestSearchAccessCheckErrorRefusesAndIsNotKept(t *testing.T) {
	f, entry := newSearchAPI(t, "")
	p := newPodHarness(t, entry)
	startNameInformers(t, entry)
	f.set(func() { f.reviewErr = true })
	code, body, _ := p.searchFor("alice", "")
	if code == http.StatusOK || strings.Contains(body, "x-pods") {
		t.Fatalf("the check failed and names were shown: %d %s", code, body)
	}
	f.set(func() { f.reviewErr = false })
	if code, body, _ := p.searchFor("alice", ""); code != http.StatusOK || !strings.Contains(body, "x-pods") {
		t.Fatalf("a failed check was remembered: %d %s", code, body)
	}
}

func TestSearchFromTheCacheStopsAfterARightIsTakenAway(t *testing.T) {
	f, entry := newSearchAPI(t, "")
	p := newPodHarness(t, entry)
	startNameInformers(t, entry)
	now := time.Now()
	var mu sync.Mutex
	p.h.listAccess.now = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	advance := func(d time.Duration) { mu.Lock(); defer mu.Unlock(); now = now.Add(d) }

	p.searchFor("alice", "")
	f.set(func() { delete(f.rights["alice"], "nodes") })
	advance(listAccessTTL - time.Second)
	if _, body, _ := p.searchFor("alice", ""); !strings.Contains(body, "x-nodes") {
		t.Fatalf("within the TTL: %s", body)
	}
	advance(time.Second)
	if _, body, _ := p.searchFor("alice", ""); strings.Contains(body, "x-nodes") {
		t.Fatalf("after the TTL a taken-away right still shows: %s", body)
	}
}

func TestSearchFromTheCacheOfTheResolvedEntryOnly(t *testing.T) {
	_, home := newSearchAPI(t, "home-")
	otherAPI, other := newSearchAPI(t, "other-")
	other.Name = "other"
	p := newPodHarness(t, home, other)
	startNameInformers(t, home)
	startNameInformers(t, other)
	for range 2 {
		for c, not := range map[string]string{"home": "other-x", "other": "home-x"} {
			code, body, _ := p.searchFor("alice", c)
			if code != http.StatusOK || !strings.Contains(body, c+"-x-pods") || strings.Contains(body, not) {
				t.Fatalf("%s: %d %s", c, code, body)
			}
		}
	}
	// the same name, new entry: no informer yet, so the caller's own lists
	replaced, err := clusters.EntryFromRESTConfig("other", rest.CopyConfig(other.RESTConfig), "")
	if err != nil {
		t.Fatal(err)
	}
	p.h.Clusters.Remove("other")
	p.h.Clusters.Add(replaced)
	before := otherAPI.listsBy("alice")
	if code, body, _ := p.searchFor("alice", "other"); code != http.StatusOK {
		t.Fatal(code, body)
	}
	if got := otherAPI.listsBy("alice") - before; got != len(watchedKinds) {
		t.Errorf("a replaced entry was served from an older entry's cache: %d lists", got)
	}
}

func TestSearchFromTheCacheKeepsTheSessionToItsCluster(t *testing.T) {
	_, home := newSearchAPI(t, "home-")
	_, other := newSearchAPI(t, "other-")
	other.Name = "other"
	p := newPodHarness(t, home, other)
	startNameInformers(t, other)
	_ = p.mgr.Sessions.Create(testSession("s-pinned", "alice", "home"))
	if code, body, _ := p.searchFor("pinned", "other"); code != http.StatusForbidden || strings.Contains(body, "other-x") {
		t.Fatalf("%d %s", code, body)
	}
}

type fakeNameCache struct{ usable, ready bool }

func (c fakeNameCache) Usable(schema.GroupVersionResource) bool { return c.usable }
func (c fakeNameCache) Keys(schema.GroupVersionResource, func(string) bool) ([]string, bool) {
	return []string{"a/x-stale"}, c.ready
}

func TestSearchFallsBackToTheCallersListWhenTheCacheIsNotUsable(t *testing.T) {
	f, entry := newSearchAPI(t, "")
	p := newPodHarness(t, entry)
	for _, c := range []clusters.NameCache{fakeNameCache{usable: false, ready: true}, fakeNameCache{usable: true, ready: false}} {
		entry.SetNameCache(c)
		p.forgetNames()
		before := f.listsBy("alice")
		code, body, _ := p.searchFor("alice", "")
		if code != http.StatusOK || strings.Contains(body, "stale") || f.listsBy("alice")-before != len(watchedKinds) {
			t.Errorf("%+v: %d %s", c, code, body)
		}
	}
}

func TestSearchFallsBackWhenVinaireMayNotList(t *testing.T) {
	f, entry := newSearchAPI(t, "")
	f.rights[vinairesOwn] = nil
	p := newPodHarness(t, entry)
	done := make(chan struct{})
	ctx := t.Context()
	go func() { defer close(done); stream.StartWorkloadInformers(ctx, entry, stream.NewHub()) }()
	t.Cleanup(func() { <-done })
	tried := func() (n int) {
		for _, r := range watchedKinds {
			if f.count(vinairesOwn+" GET "+r)+f.count(vinairesOwn+" WATCH "+r) > 0 {
				n++
			}
		}
		return n
	}
	for deadline := time.Now().Add(20 * time.Second); tried() < len(watchedKinds); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the informers didn't try")
		}
	}
	code, body, _ := p.searchFor("alice", "")
	if code != http.StatusOK || !strings.Contains(body, "x-pods") || f.listsBy("alice") != len(watchedKinds) {
		t.Fatalf("%d %s", code, body)
	}
}

// The search gets names out of the informers, so it can't change an object; held all the same.
func TestSearchDoesNotChangeCachedObjects(t *testing.T) {
	_, entry := newSearchAPI(t, "")
	p := newPodHarness(t, entry)
	startNameInformers(t, entry)
	cached, ok := entry.PodCache().Pods("")
	if !ok || len(cached) == 0 {
		t.Fatal("nothing cached")
	}
	before := make([]*corev1.Pod, len(cached))
	for i := range cached {
		before[i] = cached[i].DeepCopy()
	}
	p.searchFor("alice", "")
	for i := range cached {
		if !equality.Semantic.DeepEqual(cached[i], before[i]) {
			t.Errorf("the search changed the cached pod %s/%s", before[i].Namespace, before[i].Name)
		}
	}
}

// No new informer, and nothing but the watched kinds in the name cache: never Secrets or ConfigMaps.
func TestSearchAddsNoInformer(t *testing.T) {
	f, entry := newSearchAPI(t, "")
	p := newPodHarness(t, entry)
	startNameInformers(t, entry)
	p.searchFor("alice", "")
	f.set(func() {
		for key := range f.asked {
			if rest, ok := strings.CutPrefix(key, vinairesOwn+" "); ok {
				_, resource, _ := strings.Cut(rest, " ")
				if !slices.Contains(watchedKinds, resource) {
					t.Errorf("Vinaire's identity asked for %s", rest)
				}
			}
		}
	})
	for resource, k := range searchedKinds {
		gvr := schema.GroupVersionResource{Group: k.group, Version: "v1", Resource: resource}
		if got, want := entry.NameCache().Usable(gvr), slices.Contains(watchedKinds, resource); got != want {
			t.Errorf("%s: cached = %v", resource, got)
		}
	}
}

// A kind that is too slow is named, and what the others found is given.
func TestSearchNamesTheKindsItCouldNotSearch(t *testing.T) {
	f, entry := newSearchAPI(t, "")
	f.set(func() { f.hang["secrets"] = true })
	p := newPodHarness(t, entry)
	p.h.searchBudget = time.Second
	var mu sync.Mutex
	var missed []string
	p.h.SearchUnsearched = func(kind string) { mu.Lock(); defer mu.Unlock(); missed = append(missed, kind) }
	code, body, skipped := p.searchFor("alice", "")
	if code != http.StatusOK || skipped != "Secret" || !strings.Contains(body, "x-pods") || !strings.Contains(body, "x-ingresses") {
		t.Fatalf("%d %q %s", code, skipped, body)
	}
	if !slices.Equal(missed, []string{"Secret"}) {
		t.Errorf("counted %v", missed)
	}
	// a kind that may not be listed is not "not searched"
	if _, _, skipped := p.searchFor("bob", ""); skipped != "" {
		t.Errorf("bob: %q", skipped)
	}
}
