package api

import (
	"encoding/json"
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
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"

	"github.com/f1nn17/vinaire/backend/internal/authn"
	"github.com/f1nn17/vinaire/backend/internal/clusters"
	"github.com/f1nn17/vinaire/backend/internal/stream"
)

const vinairesOwn = "vinaires-own"

// podAPI is an API server with pods and per-token rights on them: rights[token]["*"] is cluster-wide,
// rights[token][ns] one namespace. It also serves the informers' watches.
type podAPI struct {
	mu        sync.Mutex
	pods      []corev1.Pod // in the order the API server lists them: by namespace/name
	rights    map[string]map[string]bool
	asked     map[string]int // "token verb path" -> requests
	reviewErr bool
	stop      chan struct{}
}

func testPod(ns, name, node string) corev1.Pod {
	return corev1.Pod{
		TypeMeta:   metav1.TypeMeta{Kind: "Pod", APIVersion: "v1"},
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, ResourceVersion: "7", Labels: map[string]string{"app": name}},
		Spec: corev1.PodSpec{NodeName: node, Containers: []corev1.Container{{Name: "app", Image: "nginx",
			Resources: corev1.ResourceRequirements{Requests: corev1.ResourceList{
				corev1.ResourceCPU: resource.MustParse("100m"), corev1.ResourceMemory: resource.MustParse("64Mi")}}}}},
		Status: corev1.PodStatus{Phase: corev1.PodRunning},
	}
}

func newPodAPI(t *testing.T, prefix string) (*podAPI, *clusters.Entry) {
	t.Helper()
	f := &podAPI{
		// "a-b/..." sorts before "a/..." in the API server's key order
		pods:   []corev1.Pod{testPod("a-b", prefix+"one", "n1"), testPod("a", prefix+"three", "n1"), testPod("a", prefix+"two", "n2"), testPod("b", prefix+"four", "n2")},
		rights: map[string]map[string]bool{vinairesOwn: {"*": true}, "alice": {"*": true}, "bob": {"a": true}},
		asked:  map[string]int{},
		stop:   make(chan struct{}),
	}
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

func forbid(w http.ResponseWriter, message string) {
	w.WriteHeader(http.StatusForbidden)
	_ = json.NewEncoder(w).Encode(metav1.Status{TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"},
		Status: "Failure", Reason: metav1.StatusReasonForbidden, Code: 403, Message: message})
}

func (f *podAPI) serve(w http.ResponseWriter, r *http.Request) {
	token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	kind, ns := parts[len(parts)-1], ""
	if len(parts) == 5 && parts[2] == "namespaces" {
		ns = parts[3]
	}
	watching := r.URL.Query().Get("watch") == "true"
	w.Header().Set("Content-Type", "application/json")

	f.mu.Lock()
	verb := r.Method
	if watching {
		verb = "WATCH"
	}
	f.asked[token+" "+verb+" "+r.URL.Path]++
	may := f.rights[token]["*"] || (ns != "" && f.rights[token][ns])

	if kind == "selfsubjectaccessreviews" {
		defer f.mu.Unlock()
		if f.reviewErr {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		var review struct {
			Spec struct {
				ResourceAttributes struct{ Verb, Resource, Group, Namespace string }
			}
		}
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &review)
		a := review.Spec.ResourceAttributes
		allowed := a.Verb == "list" && a.Resource == "pods" && a.Group == "" &&
			(f.rights[token]["*"] || (a.Namespace != "" && f.rights[token][a.Namespace]))
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"kind": "SelfSubjectAccessReview", "apiVersion": "authorization.k8s.io/v1",
			"status": map[string]any{"allowed": allowed}})
		return
	}
	var items []corev1.Pod
	for _, p := range f.pods {
		if ns == "" || p.Namespace == ns {
			items = append(items, p)
		}
	}
	f.mu.Unlock()

	if kind == "pods" && !may {
		forbid(w, `pods is forbidden: User "`+token+`" cannot list resource "pods"`)
		return
	}
	if watching {
		if r.URL.Query().Get("sendInitialEvents") == "true" {
			enc := json.NewEncoder(w)
			if kind == "pods" {
				for _, p := range items {
					_ = enc.Encode(map[string]any{"type": "ADDED", "object": p})
				}
			}
			_ = enc.Encode(map[string]any{"type": "BOOKMARK", "object": map[string]any{"kind": listedKinds[kind][0], "apiVersion": listedKinds[kind][1],
				"metadata": map[string]any{"resourceVersion": "9", "annotations": map[string]string{metav1.InitialEventsAnnotationKey: "true"}}}})
		}
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
		case <-f.stop:
		}
		return
	}
	switch kind {
	case "pods":
		_ = json.NewEncoder(w).Encode(corev1.PodList{TypeMeta: metav1.TypeMeta{Kind: "PodList", APIVersion: "v1"},
			ListMeta: metav1.ListMeta{ResourceVersion: "9"}, Items: items})
	case "namespaces":
		_, _ = io.WriteString(w, `{"kind":"NamespaceList","apiVersion":"v1","items":[{"metadata":{"name":"a"}},{"metadata":{"name":"b"}}]}`)
	case "nodes":
		_, _ = io.WriteString(w, `{"kind":"NodeList","apiVersion":"v1","metadata":{"resourceVersion":"9"},"items":[{"metadata":{"name":"n1"},"status":{"allocatable":{"cpu":"4","memory":"8Gi","pods":"110"}}}]}`)
	default:
		_, _ = io.WriteString(w, `{"kind":"List","apiVersion":"v1","metadata":{"resourceVersion":"9"},"items":[]}`)
	}
}

// what the other informers' initial bookmark is an object of
var listedKinds = map[string][2]string{
	"pods": {"Pod", "v1"}, "nodes": {"Node", "v1"}, "jobs": {"Job", "batch/v1"}, "deployments": {"Deployment", "apps/v1"},
	"statefulsets": {"StatefulSet", "apps/v1"}, "daemonsets": {"DaemonSet", "apps/v1"},
}

func (f *podAPI) count(prefix string) (n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for k, c := range f.asked {
		if strings.HasPrefix(k, prefix) {
			n += c
		}
	}
	return n
}

// listsBy counts token's own pod lists.
func (f *podAPI) listsBy(token string) (n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for k, c := range f.asked {
		if strings.HasPrefix(k, token+" GET ") && strings.HasSuffix(k, "/pods") {
			n += c
		}
	}
	return n
}

type podHarness struct {
	h   *Handler
	mgr *authn.Manager
}

func newPodHarness(t *testing.T, entries ...*clusters.Entry) podHarness {
	t.Helper()
	reg := clusters.NewRegistry()
	for _, e := range entries {
		reg.Add(e)
	}
	mgr, err := authn.NewManager(t.Context(), authn.ManagerConfig{AuthMode: "token", CookieSameSite: "strict"})
	if err != nil {
		t.Fatal(err)
	}
	for _, tok := range []string{"alice", "bob"} {
		_ = mgr.Sessions.Create(&authn.Session{ID: "s-" + tok, K8sToken: tok, ExpiresAt: time.Now().Add(time.Hour)})
	}
	return podHarness{NewHandler(reg, mgr, ObservabilityConfig{}), mgr}
}

func (p podHarness) get(handler http.HandlerFunc, token, url, cluster string) (int, string) {
	r := httptest.NewRequest(http.MethodGet, url, nil)
	r.AddCookie(&http.Cookie{Name: "vinaire_session", Value: "s-" + token})
	if cluster != "" {
		r.Header.Set(clusterHeader, cluster)
	}
	w := httptest.NewRecorder()
	p.mgr.Middleware(handler).ServeHTTP(w, r)
	return w.Code, w.Body.String()
}

func (p podHarness) pods(token, namespace string) (int, string) {
	return p.get(p.h.Pods, token, "/api/v1/pods?namespace="+namespace, "")
}

// startInformers runs the real live-update informers for entry and waits for its pod cache.
func startInformers(t *testing.T, entry *clusters.Entry) {
	t.Helper()
	done := make(chan struct{})
	ctx := t.Context()
	go func() {
		defer close(done)
		stream.StartWorkloadInformers(ctx, entry, stream.NewHub())
	}()
	t.Cleanup(func() { <-done })
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if c := entry.PodCache(); c != nil && c.Usable() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the pod cache never became usable")
		}
	}
}

// What comes from the cache is byte for byte what the caller's own list gives, and costs no list.
func TestPodsFromTheCacheAreWhatADirectListGives(t *testing.T) {
	f, entry := newPodAPI(t, "")
	direct := newPodHarness(t, entry)
	want := map[string]string{}
	for _, ns := range []string{"", "a", "b", "empty"} {
		code, body := direct.pods("alice", ns)
		if code != http.StatusOK {
			t.Fatal(code, body)
		}
		want[ns] = body
	}
	_, namespaces := direct.get(direct.h.Namespaces, "alice", "/api/v1/namespaces", "")
	_, capacity := direct.get(direct.h.Capacity, "alice", "/api/v1/capacity", "")

	startInformers(t, entry)
	before := f.listsBy("alice")
	for ns, body := range want {
		if code, got := direct.pods("alice", ns); code != http.StatusOK || got != body {
			t.Errorf("namespace %q from the cache:\n %d %s\nwant %s", ns, code, got, body)
		}
	}
	if _, got := direct.get(direct.h.Namespaces, "alice", "/api/v1/namespaces", ""); got != namespaces {
		t.Errorf("namespaces: %s, want %s", got, namespaces)
	}
	if _, got := direct.get(direct.h.Capacity, "alice", "/api/v1/capacity", ""); got != capacity {
		t.Errorf("capacity: %s, want %s", got, capacity)
	}
	if n := f.listsBy("alice") - before; n != 0 {
		t.Errorf("alice listed pods %d times although the cache is usable", n)
	}
}

// Who may not list gets the API server's own refusal, as without the cache; a namespace's right gives that
// namespace only.
func TestPodsFromTheCacheNeedTheCallersOwnRight(t *testing.T) {
	f, entry := newPodAPI(t, "")
	p := newPodHarness(t, entry)
	codeAll, refusedAll := p.pods("bob", "")
	codeB, refusedB := p.pods("bob", "b")
	if codeAll != http.StatusForbidden || codeB != http.StatusForbidden {
		t.Fatal(codeAll, codeB)
	}
	startInformers(t, entry)
	for range 2 { // cold and warm
		if code, body := p.pods("alice", ""); code != http.StatusOK {
			t.Fatal(code, body)
		}
		if code, body := p.pods("bob", ""); code != codeAll || body != refusedAll {
			t.Errorf("bob, cluster-wide: %d %s, want %d %s", code, body, codeAll, refusedAll)
		}
		if code, body := p.pods("bob", "b"); code != codeB || body != refusedB {
			t.Errorf("bob, namespace b: %d %s, want %d %s", code, body, codeB, refusedB)
		}
	}
	before := f.listsBy("bob")
	code, body := p.pods("bob", "a")
	if code != http.StatusOK || !strings.Contains(body, `"two"`) || strings.Contains(body, `"four"`) || strings.Contains(body, `"one"`) {
		t.Errorf("bob, namespace a: %d %s", code, body)
	}
	if f.listsBy("bob") != before {
		t.Error("bob's allowed namespace didn't come from the cache")
	}
	// the counts on the Namespaces page are unknown to who can't list every pod, as before
	if _, got := p.get(p.h.Namespaces, "bob", "/api/v1/namespaces", ""); strings.Contains(got, `"pods":2`) {
		t.Errorf("bob sees pod counts: %s", got)
	}
}

func TestPodAccessCheckErrorRefusesAndIsNotKept(t *testing.T) {
	f, entry := newPodAPI(t, "")
	p := newPodHarness(t, entry)
	startInformers(t, entry)
	setErr := func(v bool) { f.mu.Lock(); defer f.mu.Unlock(); f.reviewErr = v }

	setErr(true)
	code, body := p.pods("alice", "")
	if code == http.StatusOK || strings.Contains(body, `"one"`) {
		t.Fatalf("the check failed and pods were shown: %d %s", code, body)
	}
	setErr(false)
	if code, body := p.pods("alice", ""); code != http.StatusOK {
		t.Fatalf("a failed check was remembered: %d %s", code, body)
	}
}

func TestPodsFromTheCacheStopAfterARightIsTakenAway(t *testing.T) {
	if listAccessTTL > 10*time.Second {
		t.Fatalf("listAccessTTL is %s: a taken-away right may show for at most 10 s", listAccessTTL)
	}
	f, entry := newPodAPI(t, "")
	p := newPodHarness(t, entry)
	startInformers(t, entry)
	now := time.Now()
	var mu sync.Mutex
	p.h.listAccess.now = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	advance := func(d time.Duration) { mu.Lock(); defer mu.Unlock(); now = now.Add(d) }

	p.pods("alice", "")
	f.mu.Lock()
	delete(f.rights, "alice")
	f.mu.Unlock()
	advance(listAccessTTL - time.Second)
	if code, _ := p.pods("alice", ""); code != http.StatusOK {
		t.Fatalf("within the TTL: %d", code)
	}
	advance(time.Second)
	if code, body := p.pods("alice", ""); code != http.StatusForbidden {
		t.Fatalf("after the TTL a taken-away right still shows: %d %s", code, body)
	}
}

// Each cluster entry answers from its own informer and its own check, and a replaced entry starts with neither.
func TestPodsFromTheCacheOfTheResolvedEntryOnly(t *testing.T) {
	_, home := newPodAPI(t, "home-")
	otherAPI, other := newPodAPI(t, "other-")
	other.Name = "other"
	p := newPodHarness(t, home, other)
	startInformers(t, home)
	startInformers(t, other)
	for range 2 {
		for _, c := range []string{"home", "other"} {
			code, body := p.get(p.h.Pods, "alice", "/api/v1/pods", c)
			if code != http.StatusOK || !strings.Contains(body, c+"-one") || strings.Count(body, c+"-") < 4 {
				t.Fatalf("%s: %d %s", c, code, body)
			}
		}
	}
	// the same name, new entry (replaced credentials): no informer yet, so the caller's own list
	replaced, err := clusters.EntryFromRESTConfig("other", rest.CopyConfig(other.RESTConfig), "")
	if err != nil {
		t.Fatal(err)
	}
	p.h.Clusters.Remove("other")
	p.h.Clusters.Add(replaced)
	before := otherAPI.listsBy("alice")
	if code, body := p.get(p.h.Pods, "alice", "/api/v1/pods", "other"); code != http.StatusOK {
		t.Fatal(code, body)
	}
	if otherAPI.listsBy("alice") != before+1 {
		t.Error("a replaced entry was served from an older entry's cache")
	}
}

// A session signed in to one cluster gets nothing out of another cluster's cache.
func TestPodsFromTheCacheKeepTheSessionToItsCluster(t *testing.T) {
	_, home := newPodAPI(t, "home-")
	_, other := newPodAPI(t, "other-")
	other.Name = "other"
	p := newPodHarness(t, home, other)
	startInformers(t, other)
	_ = p.mgr.Sessions.Create(&authn.Session{ID: "s-pinned", K8sToken: "alice", Cluster: "home", ExpiresAt: time.Now().Add(time.Hour)})
	if code, body := p.get(p.h.Pods, "pinned", "/api/v1/pods", "other"); code != http.StatusForbidden || strings.Contains(body, "other-one") {
		t.Fatalf("%d %s", code, body)
	}
}

type fakePodCache struct {
	usable, ready bool
	pods          []*corev1.Pod
}

func (c fakePodCache) Usable() bool                      { return c.usable }
func (c fakePodCache) Pods(string) ([]*corev1.Pod, bool) { return c.pods, c.ready }

func TestPodsFallBackToTheCallersListWhenTheCacheIsNotUsable(t *testing.T) {
	f, entry := newPodAPI(t, "")
	p := newPodHarness(t, entry)
	stale := []*corev1.Pod{{ObjectMeta: metav1.ObjectMeta{Namespace: "a", Name: "stale"}}}
	for _, c := range []clusters.PodCache{fakePodCache{usable: false, ready: true, pods: stale}, fakePodCache{usable: true, ready: false, pods: stale}} {
		entry.SetPodCache(c)
		before := f.listsBy("alice")
		code, body := p.pods("alice", "")
		if code != http.StatusOK || strings.Contains(body, "stale") || f.listsBy("alice") != before+1 {
			t.Errorf("%+v: %d %s", c, code, body)
		}
	}
	// a namespace that is no namespace name is the API server's business
	entry.SetPodCache(fakePodCache{usable: true, ready: true, pods: stale})
	if _, body := p.pods("alice", "Not_A_Name"); strings.Contains(body, "stale") {
		t.Errorf("served from the cache: %s", body)
	}
}

// Vinaire itself not allowed to list pods: nothing to serve from, everything works as before.
func TestPodsFallBackWhenVinaireMayNotList(t *testing.T) {
	f, entry := newPodAPI(t, "")
	f.rights[vinairesOwn] = nil
	p := newPodHarness(t, entry)
	ctx := t.Context()
	done := make(chan struct{})
	go func() { defer close(done); stream.StartWorkloadInformers(ctx, entry, stream.NewHub()) }()
	t.Cleanup(func() { <-done })
	for deadline := time.Now().Add(20 * time.Second); f.count(vinairesOwn+" ") == 0 || f.count(vinairesOwn+" WATCH /api/v1/pods")+f.count(vinairesOwn+" GET /api/v1/pods") < 2; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the informer didn't try")
		}
	}
	code, body := p.pods("alice", "")
	if code != http.StatusOK || !strings.Contains(body, `"one"`) || f.listsBy("alice") != 1 {
		t.Fatalf("%d %s", code, body)
	}
}

func TestPodHandlersDoNotChangeCachedObjects(t *testing.T) {
	_, entry := newPodAPI(t, "")
	p := newPodHarness(t, entry)
	startInformers(t, entry)
	cached, ok := entry.PodCache().Pods("")
	if !ok || len(cached) == 0 {
		t.Fatal("nothing cached")
	}
	before := make([]*corev1.Pod, len(cached))
	for i := range cached {
		before[i] = cached[i].DeepCopy()
	}
	for _, c := range []struct {
		h   http.HandlerFunc
		url string
	}{{p.h.Pods, "/api/v1/pods"}, {p.h.Pods, "/api/v1/pods?namespace=a"}, {p.h.Namespaces, "/api/v1/namespaces"}, {p.h.Capacity, "/api/v1/capacity"}} {
		if code, body := p.get(c.h, "alice", c.url, ""); code != http.StatusOK {
			t.Fatal(code, body)
		}
	}
	for i := range cached {
		if !equality.Semantic.DeepEqual(cached[i], before[i]) {
			t.Errorf("a handler changed the cached pod %s/%s", before[i].Namespace, before[i].Name)
		}
	}
}

// The cache is the live stream's informers and nothing more: no other kind, never Secrets or ConfigMaps.
func TestPodCacheAddsNoInformer(t *testing.T) {
	f, entry := newPodAPI(t, "")
	startInformers(t, entry)
	want := []string{"daemonsets", "deployments", "jobs", "nodes", "pods", "statefulsets"}
	var got []string
	f.mu.Lock()
	defer f.mu.Unlock()
	for k := range f.asked {
		if rest, ok := strings.CutPrefix(k, vinairesOwn+" "); ok {
			kind := rest[strings.LastIndex(rest, "/")+1:]
			if !slices.Contains(want, kind) {
				t.Errorf("Vinaire's identity asked for %s", rest)
			}
			if !slices.Contains(got, kind) {
				got = append(got, kind)
			}
		}
	}
	if !slices.Contains(got, "pods") {
		t.Errorf("asked only %v", got)
	}
}
