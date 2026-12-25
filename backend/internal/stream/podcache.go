package stream

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/cache"
)

// podCacheSettle is how long after a failed list or watch the cache is still not trusted: a watch that was
// re-established may not have delivered what it missed yet.
const podCacheSettle = 30 * time.Second

// informerCache is one live-update informer seen as a cache that lists may be served from. It remembers whether the
// informer's own calls succeed: a cache whose watch is broken (or that Vinaire may no longer list) keeps its old
// objects, and those must not be served as the current state.
type informerCache struct {
	indexer cache.Indexer
	synced  func() bool
	now     func() time.Time

	mu           sync.Mutex
	lastOK, fail time.Time
	failing      bool
}

func (p *informerCache) ok() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.failing = false
	p.lastOK = p.now()
}

func (p *informerCache) failed() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.failing = true
	p.fail = p.now()
}

func (p *informerCache) Usable() bool {
	if p.synced == nil || !p.synced() {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.failing || p.lastOK.IsZero() {
		return false
	}
	return p.fail.IsZero() || p.now().Sub(p.fail) >= podCacheSettle
}

// Pods makes the pod informer's cache a clusters.PodCache.
func (p *informerCache) Pods(namespace string) ([]*corev1.Pod, bool) {
	if !p.Usable() {
		return nil, false
	}
	var objs []any
	if namespace == "" {
		objs = p.indexer.List()
	} else {
		var err error
		if objs, err = p.indexer.ByIndex(cache.NamespaceIndex, namespace); err != nil {
			return nil, false
		}
	}
	pods := make([]*corev1.Pod, 0, len(objs))
	for _, o := range objs {
		if pod, ok := o.(*corev1.Pod); ok {
			pods = append(pods, pod)
		}
	}
	return pods, true
}

// observed makes the factory's one informer of a kind with its list and watch calls observed. It is the same
// informer the live updates use, not a second one.
func observed[L runtime.Object](p *informerCache, example runtime.Object,
	list func(kubernetes.Interface, context.Context, metav1.ListOptions) (L, error),
	watcher func(kubernetes.Interface, context.Context, metav1.ListOptions) (watch.Interface, error),
) func(kubernetes.Interface, time.Duration) cache.SharedIndexInformer {
	return func(client kubernetes.Interface, resync time.Duration) cache.SharedIndexInformer {
		lw := &cache.ListWatch{
			ListWithContextFunc: func(ctx context.Context, o metav1.ListOptions) (runtime.Object, error) {
				l, err := list(client, ctx, o)
				if err != nil {
					p.failed()
					return nil, err
				}
				p.ok()
				return l, nil
			},
			WatchFuncWithContext: func(ctx context.Context, o metav1.ListOptions) (watch.Interface, error) {
				w, err := watcher(client, ctx, o)
				if err != nil {
					p.failed()
					return nil, err
				}
				p.ok()
				return w, nil
			},
		}
		return cache.NewSharedIndexInformer(cache.ToListWatcherWithWatchListSemantics(lw, client), example, resync,
			cache.Indexers{cache.NamespaceIndex: cache.MetaNamespaceIndexFunc})
	}
}

// informerNames is the watched kinds' names, as a clusters.NameCache.
type informerNames map[schema.GroupVersionResource]*informerCache

func (n informerNames) Usable(gvr schema.GroupVersionResource) bool {
	c, ok := n[gvr]
	return ok && c.Usable()
}

// Keys reads the informer's keys only: it touches no object.
func (n informerNames) Keys(gvr schema.GroupVersionResource, match func(string) bool) ([]string, bool) {
	if !n.Usable(gvr) {
		return nil, false
	}
	var out []string
	for _, k := range n[gvr].indexer.ListKeys() {
		if match(k[strings.IndexByte(k, '/')+1:]) {
			out = append(out, k)
		}
	}
	slices.Sort(out)
	return out, true
}

// onWatchError marks an error that arrives inside an established watch (an expired resourceVersion, for one).
func (p *informerCache) onWatchError(ctx context.Context, r *cache.Reflector, err error) {
	if !errors.Is(err, io.EOF) { // EOF is how a watch normally ends
		p.failed()
	}
	cache.DefaultWatchErrorHandler(ctx, r, err)
}
