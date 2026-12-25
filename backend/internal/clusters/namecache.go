package clusters

import "k8s.io/apimachinery/pkg/runtime/schema"

// NameCache is the object names the live-update informers of one cluster hold, filled with Vinaire's own identity.
// Only the search may read it (internal/api/search.go, owner's decision of 2026-12-25), and may only show a kind to
// a person after the cluster said they may list it themselves. It holds the watched kinds only: never Secrets or
// ConfigMaps. It gives names, not objects.
type NameCache interface {
	// Usable says whether the copy of gvr can stand in for a list made now; false for a kind that isn't watched.
	Usable(gvr schema.GroupVersionResource) bool
	// Keys returns "namespace/name" ("name" for a cluster-scoped kind) of the objects whose name match accepts, in
	// the order the API server lists them. ok is false when the copy of gvr isn't usable.
	Keys(gvr schema.GroupVersionResource, match func(name string) bool) (keys []string, ok bool)
}

// NameCache returns the name cache of exactly this entry, or nil.
func (e *Entry) NameCache() NameCache {
	if p := e.names.Load(); p != nil {
		return *p
	}
	return nil
}

// SetNameCache attaches (or, with nil, detaches) the name cache of this entry's informers.
func (e *Entry) SetNameCache(c NameCache) {
	if c == nil {
		e.names.Store(nil)
		return
	}
	e.names.Store(&c)
}
