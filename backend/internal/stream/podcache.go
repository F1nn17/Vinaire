package stream

import (
	"context"
	"errors"
	"io"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/cache"
)

// podCacheSettle is how long after a failed list or watch the cache is still not trusted: a watch that was
// re-established may not have delivered what it missed yet.
const podCacheSettle = 30 * time.Second

// informerPods is the pod informer seen as a clusters.PodCache. It remembers whether the informer's own calls
// succeed: a cache whose watch is broken (or that Vinaire may no longer list) keeps its old objects, and those
// must not be served as the current state.
type informerPods struct {
	indexer cache.Indexer
	synced  func() bool
	now     func() time.Time

	mu           sync.Mutex
	lastOK, fail time.Time
	failing      bool
}

func (p *informerPods) ok() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.failing = false
	p.lastOK = p.now()
}

func (p *informerPods) failed() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.failing = true
	p.fail = p.now()
}

func (p *informerPods) Usable() bool {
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

func (p *informerPods) Pods(namespace string) ([]*corev1.Pod, bool) {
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

// podInformer makes the factory's one pod informer with its list and watch calls observed. It is the same
// informer the live updates use, not a second one.
func podInformer(p *informerPods) func(kubernetes.Interface, time.Duration) cache.SharedIndexInformer {
	return func(client kubernetes.Interface, resync time.Duration) cache.SharedIndexInformer {
		lw := &cache.ListWatch{
			ListWithContextFunc: func(ctx context.Context, o metav1.ListOptions) (runtime.Object, error) {
				list, err := client.CoreV1().Pods("").List(ctx, o)
				if err != nil {
					p.failed()
					return nil, err
				}
				p.ok()
				return list, nil
			},
			WatchFuncWithContext: func(ctx context.Context, o metav1.ListOptions) (watch.Interface, error) {
				w, err := client.CoreV1().Pods("").Watch(ctx, o)
				if err != nil {
					p.failed()
					return nil, err
				}
				p.ok()
				return w, nil
			},
		}
		return cache.NewSharedIndexInformer(cache.ToListWatcherWithWatchListSemantics(lw, client), &corev1.Pod{}, resync,
			cache.Indexers{cache.NamespaceIndex: cache.MetaNamespaceIndexFunc})
	}
}

// onWatchError marks an error that arrives inside an established watch (an expired resourceVersion, for one).
func (p *informerPods) onWatchError(ctx context.Context, r *cache.Reflector, err error) {
	if !errors.Is(err, io.EOF) { // EOF is how a watch normally ends
		p.failed()
	}
	cache.DefaultWatchErrorHandler(ctx, r, err)
}
