package api

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
	authzv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/f1nn17/vinaire/backend/internal/clusters"
	"github.com/f1nn17/vinaire/backend/internal/k8s"
	"github.com/f1nn17/vinaire/backend/internal/safego"
)

// Pod lists are the one thing a person may be shown out of a cache filled with Vinaire's own identity (owner's
// decision of 2026-12-24, "read only what is allowed by the person's rights"; AGENTS.md, security checklist).
// The rules, each held by a test in podlist_test.go:
//
//   - first the cluster is asked, as the caller, whether they may list pods there (cluster-wide, or in the one
//     namespace). Only "yes" reaches the cache. "No" falls back to the caller's own list, so the refusal is the
//     API server's own; an error of the question refuses the request;
//   - the answer is kept at most listAccessTTL, per credential, registry entry and namespace;
//   - the cache is the one of the very entry the request resolved to, and only while its informer is healthy;
//   - the objects are shared with the informer and must never be changed.
const (
	listAccessTTL        = 10 * time.Second
	listAccessTimeout    = 5 * time.Second
	listAccessMaxAnswers = 20_000
)

var podsResource = schema.GroupVersionResource{Version: "v1", Resource: "pods"}

type listAnswer struct {
	allowed bool
	expires time.Time
}

type listAccess struct {
	mu      sync.Mutex
	answers map[string]listAnswer
	group   singleflight.Group
	now     func() time.Time // tests
}

func (a *listAccess) clock() time.Time {
	if a.now != nil {
		return a.now()
	}
	return time.Now()
}

// mayList asks, as cfg's identity, whether it may list gvr in namespace ("" = cluster-wide). The pod lists and the
// search (search.go) are the only askers.
func (a *listAccess) mayList(ctx context.Context, entry *clusters.Entry, cfg *rest.Config, cs *kubernetes.Clientset, gvr schema.GroupVersionResource, namespace string) (bool, error) {
	key := searchKey(entry, cfg, gvr) + "|" + namespace
	a.mu.Lock()
	if v, ok := a.answers[key]; ok && a.clock().Before(v.expires) {
		a.mu.Unlock()
		return v.allowed, nil
	}
	a.mu.Unlock()

	done := a.group.DoChan(key, func() (_ any, err error) {
		// as in searchcache.go: unrecovered, singleflight would end the process
		defer func() {
			if v := recover(); v != nil {
				err = safego.Report(safego.AccessReview, v)
			}
		}()
		ask, cancel := context.WithTimeout(context.WithoutCancel(ctx), listAccessTimeout)
		defer cancel()
		asked := a.clock() // the age of an answer counts from the question
		res, err := cs.AuthorizationV1().SelfSubjectAccessReviews().Create(ask, &authzv1.SelfSubjectAccessReview{
			Spec: authzv1.SelfSubjectAccessReviewSpec{ResourceAttributes: &authzv1.ResourceAttributes{
				Verb: "list", Group: gvr.Group, Resource: gvr.Resource, Namespace: namespace,
			}},
		}, metav1.CreateOptions{})
		if err != nil {
			return false, err
		}
		a.put(key, listAnswer{allowed: res.Status.Allowed, expires: asked.Add(listAccessTTL)})
		return res.Status.Allowed, nil
	})
	select {
	case r := <-done:
		if r.Err != nil {
			return false, r.Err
		}
		return r.Val.(bool), nil
	case <-ctx.Done():
		return false, ctx.Err()
	}
}

func (a *listAccess) put(key string, v listAnswer) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.answers == nil {
		a.answers = map[string]listAnswer{}
	}
	if len(a.answers) >= listAccessMaxAnswers {
		now := a.clock()
		for k, old := range a.answers {
			if !now.Before(old.expires) {
				delete(a.answers, k)
			}
		}
		for k := range a.answers {
			if len(a.answers) < listAccessMaxAnswers {
				break
			}
			delete(a.answers, k)
		}
	}
	a.answers[key] = v
}

// listPods is what the caller's own list of pods in namespace ("" = all) returns, taken from the informer's copy
// when that is certainly the same thing. The pods are READ ONLY: they may be the informer's own.
func (h *Handler) listPods(ctx context.Context, entry *clusters.Entry, cfg *rest.Config, cs *kubernetes.Clientset, namespace string) ([]*corev1.Pod, error) {
	// a namespace that isn't a valid name goes to the API server, which says what it thinks of it
	if c := entry.PodCache(); c != nil && c.Usable() && (namespace == "" || len(validation.IsDNS1123Label(namespace)) == 0) {
		allowed, err := h.listAccess.mayList(ctx, entry, cfg, cs, podsResource, namespace)
		if err != nil {
			return nil, err
		}
		if allowed {
			if pods, ok := c.Pods(namespace); ok {
				slices.SortFunc(pods, byStorageKey)
				return pods, nil
			}
		}
	}
	list, err := k8s.ListPods(ctx, cs, namespace)
	if err != nil {
		return nil, err
	}
	pods := make([]*corev1.Pod, len(list))
	for i := range list {
		pods[i] = &list[i]
	}
	return pods, nil
}

// byStorageKey orders pods as the API server lists them: by the key "namespace/name". It builds no string: under load
// the two concatenations per comparison of the earlier version were about a twelfth of all CPU (Roadmap Phase 144).
func byStorageKey(a, b *corev1.Pod) int {
	x, y := a.Namespace, b.Namespace
	if x == y {
		return strings.Compare(a.Name, b.Name)
	}
	n := min(len(x), len(y))
	if c := strings.Compare(x[:n], y[:n]); c != 0 {
		return c
	}
	// one namespace starts with the other: the "/" after the shorter one meets the longer one's next character
	if len(x) < len(y) {
		return cmp.Compare('/', y[n])
	}
	return cmp.Compare(x[n], '/')
}
