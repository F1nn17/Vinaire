package clusters

import corev1 "k8s.io/api/core/v1"

// PodCache is the live-update informer's copy of one cluster's pods, filled with Vinaire's own identity. It may
// only be shown to a person after the cluster said they may list those pods themselves (internal/api/podlist.go,
// owner's decision of 2026-12-24). It is declared here so the REST layer and the stream layer need not import
// each other.
type PodCache interface {
	// Usable says whether the copy can stand in for a list made now.
	Usable() bool
	// Pods returns the pods of namespace ("" = all). The objects are shared with the informer: READ ONLY.
	// ok is false when the copy isn't usable.
	Pods(namespace string) (pods []*corev1.Pod, ok bool)
}

// PodCache returns the pod cache of exactly this entry, or nil.
func (e *Entry) PodCache() PodCache {
	if p := e.pods.Load(); p != nil {
		return *p
	}
	return nil
}

// SetPodCache attaches (or, with nil, detaches) the pod cache of this entry's informer.
func (e *Entry) SetPodCache(c PodCache) {
	if c == nil {
		e.pods.Store(nil)
		return
	}
	e.pods.Store(&c)
}
