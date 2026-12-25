package stream

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/rest"

	"github.com/f1nn17/vinaire/backend/internal/clusters"
)

var watchedResources = map[string]struct{ group, kind string }{
	"pods": {"", "Pod"}, "nodes": {"", "Node"}, "jobs": {"batch", "Job"}, "deployments": {"apps", "Deployment"},
	"statefulsets": {"apps", "StatefulSet"}, "daemonsets": {"apps", "DaemonSet"},
}

func gvrOf(resource string) schema.GroupVersionResource {
	return schema.GroupVersionResource{Group: watchedResources[resource].group, Version: "v1", Resource: resource}
}

// informerAPI is an API server for the watched kinds: two objects of each, watches that a test can feed or break,
// with or without the watch-list request.
type informerAPI struct {
	noWatchList bool
	forbidden   string // a resource Vinaire may not list

	mu     sync.Mutex
	broken map[string]bool
	events map[string]chan map[string]any // one running watch per resource reads it
	stop   chan struct{}
}

func apiObject(resource, ns, name, version string) map[string]any {
	k := watchedResources[resource]
	apiVersion := "v1"
	if k.group != "" {
		apiVersion = k.group + "/v1"
	}
	meta := map[string]any{"name": name, "resourceVersion": version}
	if ns != "" && resource != "nodes" {
		meta["namespace"] = ns
	}
	return map[string]any{"kind": k.kind, "apiVersion": apiVersion, "metadata": meta}
}

func (f *informerAPI) serve(w http.ResponseWriter, r *http.Request) {
	resource := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
	q := r.URL.Query()
	w.Header().Set("Content-Type", "application/json")
	fail := func(code int, reason metav1.StatusReason) {
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(metav1.Status{TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"},
			Status: "Failure", Reason: reason, Code: int32(code)}) // #nosec G115 -- an HTTP status
	}
	f.mu.Lock()
	broken, events := f.broken[resource], f.events[resource]
	f.mu.Unlock()
	switch {
	case resource == f.forbidden:
		fail(http.StatusForbidden, metav1.StatusReasonForbidden)
		return
	case broken:
		fail(http.StatusInternalServerError, metav1.StatusReasonInternalError)
		return
	}
	// "a-b/..." sorts before "a/..." in the API server's key order; "keep-out" is a namespace, never a name match
	items := []map[string]any{apiObject(resource, "a-b", "web-1", "7"), apiObject(resource, "a", "web-2", "7"), apiObject(resource, "web", "db", "7")}
	if resource == "nodes" {
		items = []map[string]any{apiObject(resource, "", "db", "7"), apiObject(resource, "", "web-1", "7"), apiObject(resource, "", "web-2", "7")}
	}
	sample := apiObject(resource, "", "", "")
	if q.Get("watch") != "true" {
		_ = json.NewEncoder(w).Encode(map[string]any{"kind": watchedResources[resource].kind + "List", "apiVersion": sample["apiVersion"],
			"metadata": map[string]any{"resourceVersion": "9"}, "items": items})
		return
	}
	initial := q.Get("sendInitialEvents") == "true"
	if initial && f.noWatchList {
		fail(http.StatusUnprocessableEntity, metav1.StatusReasonInvalid)
		return
	}
	enc := json.NewEncoder(w)
	if initial {
		for _, o := range items {
			_ = enc.Encode(map[string]any{"type": "ADDED", "object": o})
		}
		sample["metadata"] = map[string]any{"resourceVersion": "9", "annotations": map[string]string{metav1.InitialEventsAnnotationKey: "true"}}
		_ = enc.Encode(map[string]any{"type": "BOOKMARK", "object": sample})
	}
	w.(http.Flusher).Flush()
	for {
		select {
		case e := <-events:
			if e == nil { // the connection is lost
				return
			}
			_ = enc.Encode(e)
			w.(http.Flusher).Flush()
		case <-r.Context().Done():
			return
		case <-f.stop:
			return
		}
	}
}

// run starts the real informers against f and waits until every kind Vinaire may list can be served.
func (f *informerAPI) run(t *testing.T) (*clusters.Entry, *subscriber, context.CancelFunc, <-chan struct{}) {
	t.Helper()
	f.broken, f.events, f.stop = map[string]bool{}, map[string]chan map[string]any{}, make(chan struct{})
	for r := range watchedResources {
		f.events[r] = make(chan map[string]any)
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(f.stop) })
	entry, err := clusters.EntryFromRESTConfig("home", &rest.Config{Host: srv.URL, BearerToken: "backend", TLSClientConfig: rest.TLSClientConfig{Insecure: true},
		ContentConfig: rest.ContentConfig{ContentType: "application/json"}}, "")
	if err != nil {
		t.Fatal(err)
	}
	hub := NewHub()
	sub := hub.subscribe()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); StartWorkloadInformers(ctx, entry, hub) }()
	t.Cleanup(func() { cancel(); <-done })
	eventually(t, "the caches are usable", func() bool {
		c := entry.NameCache()
		if c == nil || entry.PodCache() == nil {
			return false
		}
		for r := range watchedResources {
			if r != f.forbidden && !c.Usable(gvrOf(r)) {
				return false
			}
		}
		return true
	})
	return entry, sub, cancel, done
}

// An API server without the watch-list request has the first call refused, so the caches settle for podCacheSettle
// before they are trusted: hence the long wait, and the tests side by side.
func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(90 * time.Second); !ok(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("never happened: " + what)
		}
	}
}

func webNames(name string) bool { return strings.HasPrefix(name, "web-") }

// Every watched kind's names come out in the API server's order, matched by name only; nothing else is cached; and
// when the informers stop, the entry has no cache left. With and without the watch-list request.
func TestTheInformersServeTheWatchedKindsNamesAndPods(t *testing.T) {
	t.Parallel()
	for mode, noWatchList := range map[string]bool{"watch-list": false, "list and watch": true} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			entry, _, cancel, done := (&informerAPI{noWatchList: noWatchList}).run(t)
			c := entry.NameCache()
			for r := range watchedResources {
				want := []string{"a-b/web-1", "a/web-2"}
				if r == "nodes" {
					want = []string{"web-1", "web-2"}
				}
				if got, ok := c.Keys(gvrOf(r), webNames); !ok || !slices.Equal(got, want) {
					t.Errorf("%s: %v %v, want %v", r, got, ok, want)
				}
			}
			for _, r := range []string{"secrets", "configmaps"} {
				gvr := schema.GroupVersionResource{Version: "v1", Resource: r}
				if keys, ok := c.Keys(gvr, func(string) bool { return true }); ok || keys != nil || c.Usable(gvr) {
					t.Errorf("%s is served from the informers: %v", r, keys)
				}
			}
			if pods, ok := entry.PodCache().Pods("a"); !ok || len(pods) != 1 || pods[0].Name != "web-2" {
				t.Errorf("pods of namespace a: %v %v", pods, ok)
			}
			if pods, ok := entry.PodCache().Pods(""); !ok || len(pods) != 3 {
				t.Errorf("all pods: %d %v", len(pods), ok)
			}
			cancel()
			<-done
			if entry.NameCache() != nil || entry.PodCache() != nil {
				t.Error("the stopped informers' caches are still attached to the entry")
			}
		})
	}
}

// A change reaches the live updates as an event of its kind and the name cache with it.
func TestAChangeReachesTheLiveUpdatesAndTheNameCache(t *testing.T) {
	t.Parallel()
	f := &informerAPI{}
	entry, sub, _, _ := f.run(t)
	for r := range watchedResources {
		keys := func() []string { k, _ := entry.NameCache().Keys(gvrOf(r), webNames); return k }
		next := func(want string) {
			t.Helper()
			for deadline := time.After(20 * time.Second); ; {
				select {
				case e := <-sub.events:
					if e.Kind == r && e.Type == want {
						return
					}
				case <-deadline:
					t.Fatalf("%s: no %q event", r, want)
				}
			}
		}
		key := "new/web-3"
		if r == "nodes" {
			key = "web-3"
		}
		f.events[r] <- map[string]any{"type": "ADDED", "object": apiObject(r, "new", "web-3", "10")}
		next("added")
		eventually(t, r+" is added", func() bool { return slices.Contains(keys(), key) })
		f.events[r] <- map[string]any{"type": "MODIFIED", "object": apiObject(r, "new", "web-3", "11")}
		next("modified")
		f.events[r] <- map[string]any{"type": "DELETED", "object": apiObject(r, "new", "web-3", "12")}
		next("deleted")
		eventually(t, r+" is deleted", func() bool { return !slices.Contains(keys(), key) })
	}
}

// A kind Vinaire can't list, or can no longer watch, is not served; the others are.
func TestAKindThatCannotBeListedOrWatchedIsNotServed(t *testing.T) {
	t.Parallel()
	f := &informerAPI{forbidden: "jobs"}
	entry, _, _, _ := f.run(t)
	c := entry.NameCache()
	if keys, ok := c.Keys(gvrOf("jobs"), webNames); ok || c.Usable(gvrOf("jobs")) {
		t.Errorf("a forbidden kind is served: %v", keys)
	}
	broken := slices.DeleteFunc(slices.Collect(maps.Keys(watchedResources)), func(r string) bool { return r == "jobs" })
	for _, r := range broken {
		f.mu.Lock()
		f.broken[r] = true
		f.mu.Unlock()
		f.events[r] <- nil // the running watch is lost, and no new one is given
	}
	for _, r := range broken {
		eventually(t, r+" stops being served", func() bool {
			_, ok := c.Keys(gvrOf(r), webNames)
			return !ok
		})
	}
	if _, ok := entry.PodCache().Pods(""); ok {
		t.Error("pods are served although their watch fails")
	}
}
