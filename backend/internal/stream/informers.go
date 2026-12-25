package stream

import (
	"context"
	"log/slog"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/cache"

	"github.com/f1nn17/vinaire/backend/internal/clusters"
	"github.com/f1nn17/vinaire/backend/internal/rows"
)

// resyncPeriod controls how often informers replay their full cache as
// synthetic Update events, on top of real watch events. 10 minutes is
// generous for a local dev cluster; it means an occasional harmless burst
// of "modified" events with unchanged data, not a correctness issue.
const resyncPeriod = 10 * time.Minute

// StartWorkloadInformers watches Pods/Deployments/StatefulSets/DaemonSets/
// Jobs across every namespace and broadcasts add/update/delete diffs to hub
// via internal/api's row mappers, so REST responses and stream events use
// identical shaping logic. While it runs, entry carries the pod informer as its PodCache and the watched kinds'
// names as its NameCache. Blocks until ctx is cancelled.
func StartWorkloadInformers(ctx context.Context, entry *clusters.Entry, hub *Hub) {
	factory := informers.NewSharedInformerFactory(entry.Clientset, resyncPeriod)

	// registered first, so that the factory's informers are the observed ones
	caches := observeInformers(factory)
	if pods := caches[corev1.SchemeGroupVersion.WithResource("pods")]; pods != nil {
		entry.SetPodCache(pods)
		defer entry.SetPodCache(nil)
	}
	entry.SetNameCache(caches)
	defer entry.SetNameCache(nil)

	registerInformer(factory.Core().V1().Pods().Informer(), "pods", hub, rows.PodRow)
	registerInformer(factory.Apps().V1().Deployments().Informer(), "deployments", hub, rows.DeploymentRow)
	registerInformer(factory.Apps().V1().StatefulSets().Informer(), "statefulsets", hub, rows.StatefulSetRow)
	registerInformer(factory.Apps().V1().DaemonSets().Informer(), "daemonsets", hub, rows.DaemonSetRow)
	registerInformer(factory.Batch().V1().Jobs().Informer(), "jobs", hub, rows.JobRow)
	registerInformer(factory.Core().V1().Nodes().Informer(), "nodes", hub, rows.NodeRowOf)

	factory.Start(ctx.Done())

	if !cache.WaitForCacheSync(ctx.Done(),
		factory.Core().V1().Pods().Informer().HasSynced,
		factory.Apps().V1().Deployments().Informer().HasSynced,
		factory.Apps().V1().StatefulSets().Informer().HasSynced,
		factory.Apps().V1().DaemonSets().Informer().HasSynced,
		factory.Batch().V1().Jobs().Informer().HasSynced,
		factory.Core().V1().Nodes().Informer().HasSynced,
	) {
		slog.Error("stream: informer caches failed to sync before shutdown")
		return
	}
	slog.Info("stream: informer caches synced, watching for live updates")

	<-ctx.Done()
	slog.Info("stream: informers stopping")
}

// observeInformers makes the factory's informers of the watched kinds with their health observed. A kind whose
// errors can't be watched is left out: nothing is served from it.
func observeInformers(factory informers.SharedInformerFactory) informerNames {
	caches := informerNames{}
	add := func(gvr schema.GroupVersionResource, example runtime.Object, make func(*informerCache) func(kubernetes.Interface, time.Duration) cache.SharedIndexInformer) {
		c := &informerCache{now: time.Now}
		informer := factory.InformerFor(example, make(c))
		c.indexer, c.synced = informer.GetIndexer(), informer.HasSynced
		if err := informer.SetWatchErrorHandlerWithContext(c.onWatchError); err != nil {
			slog.Error("stream: cache cannot watch for errors, not serving lists from it", "kind", gvr.Resource, "error", err)
			return
		}
		caches[gvr] = c
	}
	core, apps, batch := corev1.SchemeGroupVersion, appsv1.SchemeGroupVersion, batchv1.SchemeGroupVersion
	add(core.WithResource("pods"), &corev1.Pod{}, func(c *informerCache) func(kubernetes.Interface, time.Duration) cache.SharedIndexInformer {
		return observed(c, &corev1.Pod{},
			func(k kubernetes.Interface, ctx context.Context, o metav1.ListOptions) (*corev1.PodList, error) {
				return k.CoreV1().Pods("").List(ctx, o)
			},
			func(k kubernetes.Interface, ctx context.Context, o metav1.ListOptions) (watch.Interface, error) {
				return k.CoreV1().Pods("").Watch(ctx, o)
			})
	})
	add(apps.WithResource("deployments"), &appsv1.Deployment{}, func(c *informerCache) func(kubernetes.Interface, time.Duration) cache.SharedIndexInformer {
		return observed(c, &appsv1.Deployment{},
			func(k kubernetes.Interface, ctx context.Context, o metav1.ListOptions) (*appsv1.DeploymentList, error) {
				return k.AppsV1().Deployments("").List(ctx, o)
			},
			func(k kubernetes.Interface, ctx context.Context, o metav1.ListOptions) (watch.Interface, error) {
				return k.AppsV1().Deployments("").Watch(ctx, o)
			})
	})
	add(apps.WithResource("statefulsets"), &appsv1.StatefulSet{}, func(c *informerCache) func(kubernetes.Interface, time.Duration) cache.SharedIndexInformer {
		return observed(c, &appsv1.StatefulSet{},
			func(k kubernetes.Interface, ctx context.Context, o metav1.ListOptions) (*appsv1.StatefulSetList, error) {
				return k.AppsV1().StatefulSets("").List(ctx, o)
			},
			func(k kubernetes.Interface, ctx context.Context, o metav1.ListOptions) (watch.Interface, error) {
				return k.AppsV1().StatefulSets("").Watch(ctx, o)
			})
	})
	add(apps.WithResource("daemonsets"), &appsv1.DaemonSet{}, func(c *informerCache) func(kubernetes.Interface, time.Duration) cache.SharedIndexInformer {
		return observed(c, &appsv1.DaemonSet{},
			func(k kubernetes.Interface, ctx context.Context, o metav1.ListOptions) (*appsv1.DaemonSetList, error) {
				return k.AppsV1().DaemonSets("").List(ctx, o)
			},
			func(k kubernetes.Interface, ctx context.Context, o metav1.ListOptions) (watch.Interface, error) {
				return k.AppsV1().DaemonSets("").Watch(ctx, o)
			})
	})
	add(batch.WithResource("jobs"), &batchv1.Job{}, func(c *informerCache) func(kubernetes.Interface, time.Duration) cache.SharedIndexInformer {
		return observed(c, &batchv1.Job{},
			func(k kubernetes.Interface, ctx context.Context, o metav1.ListOptions) (*batchv1.JobList, error) {
				return k.BatchV1().Jobs("").List(ctx, o)
			},
			func(k kubernetes.Interface, ctx context.Context, o metav1.ListOptions) (watch.Interface, error) {
				return k.BatchV1().Jobs("").Watch(ctx, o)
			})
	})
	add(core.WithResource("nodes"), &corev1.Node{}, func(c *informerCache) func(kubernetes.Interface, time.Duration) cache.SharedIndexInformer {
		return observed(c, &corev1.Node{},
			func(k kubernetes.Interface, ctx context.Context, o metav1.ListOptions) (*corev1.NodeList, error) {
				return k.CoreV1().Nodes().List(ctx, o)
			},
			func(k kubernetes.Interface, ctx context.Context, o metav1.ListOptions) (watch.Interface, error) {
				return k.CoreV1().Nodes().Watch(ctx, o)
			})
	})
	return caches
}

// registerInformer wires generic added/modified/deleted handling for one
// resource type onto informer, mapping each object to its row shape R via
// rowOf and broadcasting it on hub tagged with kind. R varies by resource
// kind (rows.WorkloadRow for most, rows.NodeRow for "nodes") — Event.Row is
// `any`, so any concrete row type satisfies it.
func registerInformer[T any, R any](informer cache.SharedIndexInformer, kind string, hub *Hub, rowOf func(T) R) {
	_, err := informer.AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc: func(obj any) {
			if v, ok := asResource[T](obj); ok {
				hub.Broadcast(Event{Type: "added", Kind: kind, Row: rowOf(*v)})
			}
		},
		UpdateFunc: func(oldObj, newObj any) {
			// a resync replays every cached object unchanged: with thousands of pods that flood filled every
			// client's buffer and pushed real changes out of it (Roadmap Phase 140)
			if unchanged(oldObj, newObj) {
				return
			}
			if v, ok := asResource[T](newObj); ok {
				hub.Broadcast(Event{Type: "modified", Kind: kind, Row: rowOf(*v)})
			}
		},
		DeleteFunc: func(obj any) {
			if v, ok := asResource[T](obj); ok {
				hub.Broadcast(Event{Type: "deleted", Kind: kind, Row: rowOf(*v)})
			}
		},
	})
	if err != nil {
		slog.Error("stream: failed to register informer handler", "kind", kind, "error", err)
	}
}

// unchanged reports whether an update carries the very same version of the object.
func unchanged(oldObj, newObj any) bool {
	o, errOld := meta.Accessor(oldObj)
	n, errNew := meta.Accessor(newObj)
	return errOld == nil && errNew == nil && o.GetResourceVersion() != "" && o.GetResourceVersion() == n.GetResourceVersion()
}

// asResource type-asserts obj (or, for deletes, unwraps a
// cache.DeletedFinalStateUnknown tombstone first — the informer uses that
// wrapper when it misses the actual delete event and only knows the last
// observed state).
func asResource[T any](obj any) (*T, bool) {
	if v, ok := obj.(*T); ok {
		return v, true
	}
	tombstone, ok := obj.(cache.DeletedFinalStateUnknown)
	if !ok {
		return nil, false
	}
	v, ok := tombstone.Obj.(*T)
	return v, ok
}
