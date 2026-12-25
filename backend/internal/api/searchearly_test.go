package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/f1nn17/vinaire/backend/internal/clusters"
)

// A search answers as soon as the kinds earlier in the order fill it, and asks for no more than it needs.

var laterKinds = []string{"configmaps", "ingresses", "persistentvolumeclaims", "secrets"}

// settle gives a question that shouldn't have been asked the time to arrive.
func settle() { time.Sleep(300 * time.Millisecond) }

func (f *searchAPI) eventually(t *testing.T, key string) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); f.count(key) == 0; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%q never asked", key)
		}
	}
}

type answer struct {
	code    int
	body    string
	skipped string
}

// searchSoon is a search that has to answer long before its budget is over.
func (p podHarness) searchSoon(t *testing.T) answer {
	t.Helper()
	p.h.searchBudget = time.Minute
	done := make(chan answer, 1)
	go func() {
		code, body, skipped := p.searchFor("alice", "")
		done <- answer{code, body, skipped}
	}()
	select {
	case a := <-done:
		return a
	case <-time.After(10 * time.Second):
		t.Fatal("the search waits for a question whose answer it cannot use")
		return answer{}
	}
}

func (p podHarness) searchQuery(token, q string) answer {
	r := httptest.NewRequest(http.MethodGet, "/api/v1/search?q="+q, nil)
	r.AddCookie(&http.Cookie{Name: "vinaire_session", Value: "s-" + token})
	w := httptest.NewRecorder()
	p.mgr.Middleware(http.HandlerFunc(p.h.Search)).ServeHTTP(w, r)
	return answer{w.Code, w.Body.String(), w.Header().Get(searchSkippedHeader)}
}

func kindsOf(t *testing.T, body string) (kinds []string, total int) {
	t.Helper()
	var got []SearchResult
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatal(body)
	}
	for _, g := range got {
		kinds = append(kinds, g.Kind)
	}
	return slices.Compact(kinds), len(got)
}

func TestTheLaterKindsAreNotListedWhenTheCacheFillsTheSearch(t *testing.T) {
	f, entry := newSearchAPI(t, "")
	f.set(func() { f.many["pods"] = searchResultLimit + 10 })
	p := newPodHarness(t, entry)
	startNameInformers(t, entry)
	a := p.searchSoon(t)
	if kinds, n := kindsOf(t, a.body); a.code != http.StatusOK || a.skipped != "" || n != searchResultLimit || !slices.Equal(kinds, []string{"Pod"}) {
		t.Fatal(a.code, a.skipped, n, kinds)
	}
	settle()
	for _, r := range laterKinds {
		if n := f.count("alice GET " + r); n != 0 {
			t.Errorf("%s listed %d times although nothing of it could be shown", r, n)
		}
	}
}

func TestTheLaterKindsWaitForTheCacheAndKeepTheOrder(t *testing.T) {
	f, entry := newSearchAPI(t, "")
	release := make(chan struct{})
	f.set(func() { f.hold["review nodes"] = release })
	p := newPodHarness(t, entry)
	startNameInformers(t, entry)
	p.h.searchBudget = time.Minute
	done := make(chan string, 1)
	go func() {
		_, body, _ := p.searchFor("alice", "")
		done <- body
	}()
	f.eventually(t, "alice REVIEW nodes")
	settle()
	for _, r := range laterKinds {
		if n := f.count("alice GET " + r); n != 0 {
			t.Errorf("%s listed before the cache-served kinds had answered", r)
		}
	}
	close(release)
	kinds, _ := kindsOf(t, <-done)
	var want []string
	for _, k := range searchKinds {
		want = append(want, k.kind)
	}
	if !slices.Equal(kinds, want) {
		t.Errorf("order %v, want %v", kinds, want)
	}
}

// The search stops waiting for a list it can't use, and the next one joins that very list and gets its answer.
func TestAListLeftBehindIsNotCancelled(t *testing.T) {
	f, entry := newSearchAPI(t, "")
	release := make(chan struct{})
	f.set(func() { f.many["pods"], f.hold["deployments"] = searchResultLimit, release })
	p := newPodHarness(t, entry) // no informers: every kind is the caller's own list
	a := p.searchSoon(t)
	if _, n := kindsOf(t, a.body); a.code != http.StatusOK || a.skipped != "" || n != searchResultLimit {
		t.Fatal(a.code, a.skipped, a.body)
	}
	f.eventually(t, "alice GET deployments")
	f.set(func() { delete(f.many, "pods") })
	p.forgetNames()
	done := make(chan answer, 1)
	go func() {
		code, body, skipped := p.searchFor("alice", "")
		done <- answer{code, body, skipped}
	}()
	settle() // the second search is now waiting for deployments
	close(release)
	a = <-done
	if a.code != http.StatusOK || a.skipped != "" || !strings.Contains(a.body, "x-deployments") {
		t.Fatalf("%d %q %s", a.code, a.skipped, a.body)
	}
	if n := f.count("alice GET deployments"); n != 1 {
		t.Errorf("deployments listed %d times: the list in flight wasn't shared", n)
	}
}

// The same for an access review.
func TestAReviewLeftBehindIsNotCancelled(t *testing.T) {
	f, entry := newSearchAPI(t, "")
	release := make(chan struct{})
	f.set(func() { f.many["pods"], f.hold["review deployments"] = searchResultLimit, release })
	p := newPodHarness(t, entry)
	startNameInformers(t, entry)
	if a := p.searchSoon(t); a.code != http.StatusOK || a.skipped != "" {
		t.Fatal(a.code, a.skipped, a.body)
	}
	f.eventually(t, "alice REVIEW deployments")
	// a query the pods don't fill, so this one needs the deployments
	done := make(chan answer, 1)
	go func() { done <- p.searchQuery("alice", "x-deployments") }()
	settle()
	close(release)
	a := <-done
	if a.code != http.StatusOK || a.skipped != "" || !strings.Contains(a.body, "x-deployments") {
		t.Fatalf("%d %q %s", a.code, a.skipped, a.body)
	}
	if n := f.count("alice REVIEW deployments"); n != 1 {
		t.Errorf("asked %d times: the question in flight wasn't shared", n)
	}
}

// Out of time, the later kinds are named as skipped and still asked for, so the next search finds them.
func TestTheLaterKindsAreStillAskedForAfterTheBudget(t *testing.T) {
	f, entry := newSearchAPI(t, "")
	f.set(func() { f.hold["review nodes"] = make(chan struct{}) })
	p := newPodHarness(t, entry)
	startNameInformers(t, entry)
	p.h.searchBudget = 500 * time.Millisecond
	code, body, skipped := p.searchFor("alice", "")
	if code != http.StatusOK || !strings.Contains(body, "x-pods") || skipped != "Node,PVC,ConfigMap,Secret,Ingress" {
		t.Fatalf("%d %q %s", code, skipped, body)
	}
	for _, r := range laterKinds {
		f.eventually(t, "alice GET "+r)
	}
}

func TestARefusedSearchListsNoLaterKind(t *testing.T) {
	f, entry := newSearchAPI(t, "")
	p := newPodHarness(t, entry)
	startNameInformers(t, entry)
	f.set(func() { f.reviewErr = true })
	if code, body, _ := p.searchFor("alice", ""); code == http.StatusOK {
		t.Fatal(body)
	}
	settle()
	for _, r := range laterKinds {
		if n := f.count("alice GET " + r); n != 0 {
			t.Errorf("%s listed for a refused search", r)
		}
	}
}

// noPodCache is a cache that doesn't hold pods: they are the caller's own list.
type noPodCache struct{ clusters.NameCache }

func (c noPodCache) Usable(gvr schema.GroupVersionResource) bool {
	return gvr.Resource != "pods" && c.NameCache.Usable(gvr)
}

// What the cache serves can fill the answer while an earlier kind is still being listed: still no later list.
func TestNoLaterListWhileAnEarlierKindIsStillAwaited(t *testing.T) {
	f, entry := newSearchAPI(t, "")
	release := make(chan struct{})
	f.set(func() { f.many["deployments"], f.hold["pods"] = searchResultLimit, release })
	p := newPodHarness(t, entry)
	startNameInformers(t, entry)
	real := entry.NameCache()
	entry.SetNameCache(noPodCache{real})
	t.Cleanup(func() { entry.SetNameCache(real) })
	p.h.searchBudget = time.Minute
	done := make(chan answer, 1)
	go func() { done <- p.searchQuery("alice", "x-") }()
	f.eventually(t, "alice GET pods")
	settle()
	for _, r := range laterKinds {
		if n := f.count("alice GET " + r); n != 0 {
			t.Errorf("%s listed although the deployments fill the search", r)
		}
	}
	close(release)
	a := <-done
	if kinds, n := kindsOf(t, a.body); n != searchResultLimit || !slices.Equal(kinds, []string{"Pod", "Deployment"}) {
		t.Fatal(a.code, n, kinds)
	}
}
