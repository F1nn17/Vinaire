package helm

// An upgrade, rollback or uninstall that would delete volume claims is not started without being told to (Roadmap
// Phase 172). What the release would do to each StatefulSet is worked out the way Helm does it: a three-way strategic merge of the
// manifest the release has, the one it would get, and the live object, read as the caller.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"helm.sh/helm/v3/pkg/kube"
	appsv1 "k8s.io/api/apps/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/strategicpatch"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/f1nn17/vinaire/backend/internal/scaledown"
)

// ClaimsError refuses a change that would delete volume claims; nothing was written.
type ClaimsError struct{ StatefulSets []scaledown.StatefulSet }

func (e *ClaimsError) Error() string {
	names := make([]string, 0, len(e.StatefulSets))
	for _, s := range e.StatefulSets {
		names = append(names, s.Namespace+"/"+s.Name)
	}
	return "this change deletes " + strings.Join(names, ", ") + " or removes its pods, and volume claims (PVC) would be deleted: nothing was changed; confirm to go on"
}

type claimsCheck struct {
	ctx       context.Context
	cfg       *rest.Config
	namespace string
	current   string // the manifest the release has now
}

func statefulSetsIn(manifest, namespace string) (map[[2]string]*unstructured.Unstructured, error) {
	objs, err := decodeObjects(manifest)
	if err != nil {
		return nil, err
	}
	out := map[[2]string]*unstructured.Unstructured{}
	for _, o := range objs {
		if o.GroupVersionKind().Group != "apps" || o.GetKind() != "StatefulSet" {
			continue
		}
		ns := o.GetNamespace()
		if ns == "" {
			ns = namespace
		}
		out[[2]string{ns, o.GetName()}] = o
	}
	return out, nil
}

// check returns a *ClaimsError when going to target would delete claims, and another error when it cannot tell: an
// unchecked change is not applied either.
func (c claimsCheck) check(target string) error {
	next, err := statefulSetsIn(target, c.namespace)
	if err != nil {
		return err
	}
	now, err := statefulSetsIn(c.current, c.namespace)
	if err != nil {
		return err
	}
	if len(next) == 0 && len(now) == 0 {
		return nil
	}
	cs, err := kubernetes.NewForConfig(rest.CopyConfig(c.cfg))
	if err != nil {
		return fmt.Errorf("preparing the volume claim check: %w", err)
	}
	var found []scaledown.StatefulSet
	for key, modified := range next {
		live, err := cs.AppsV1().StatefulSets(key[0]).Get(c.ctx, key[1], metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			continue // it will be created: there is nothing to remove
		}
		if err != nil {
			return fmt.Errorf("checking what happens to the volume claims of %s/%s (nothing was changed): %w", key[0], key[1], err)
		}
		result, err := merged(now[key], modified, live)
		if err != nil {
			return fmt.Errorf("checking what happens to the volume claims of %s/%s (nothing was changed): %w", key[0], key[1], err)
		}
		if n, deletes := scaledown.DeletesClaims(live, result); deletes {
			found = append(found, scaledown.StatefulSet{Namespace: key[0], Name: key[1], Replicas: n})
		}
	}
	// What the new manifest no longer has, Helm deletes, unless the live object says to keep it.
	for key := range now {
		if _, stays := next[key]; stays {
			continue
		}
		s, err := removed(c.ctx, cs, key, true)
		if err != nil {
			return err
		}
		if s != nil {
			found = append(found, *s)
		}
	}
	return claimsError(found)
}

// removed looks at a StatefulSet that is about to be deleted: non-nil when its volume claims go with it. liveKeep
// honours the resource-policy annotation on the live object, as Helm's upgrade and rollback do.
func removed(ctx context.Context, cs kubernetes.Interface, key [2]string, liveKeep bool) (*scaledown.StatefulSet, error) {
	live, err := cs.AppsV1().StatefulSets(key[0]).Get(ctx, key[1], metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("checking what happens to the volume claims of %s/%s (nothing was changed): %w", key[0], key[1], err)
	}
	if (liveKeep && kept(live.Annotations)) || !scaledown.DeletedWithClaims(live) {
		return nil, nil
	}
	return &scaledown.StatefulSet{Namespace: key[0], Name: key[1], Replicas: scaledown.Count(live), Removed: true}, nil
}

// kept is Helm's resource-policy annotation: such an object is left in the cluster.
func kept(annotations map[string]string) bool {
	return strings.ToLower(strings.TrimSpace(annotations[kube.ResourcePolicyAnno])) == kube.KeepPolicy
}

// checkUninstall is check for taking the whole release away.
func checkUninstall(ctx context.Context, cfg *rest.Config, namespace, manifest string) error {
	now, err := statefulSetsIn(manifest, namespace)
	if err != nil || len(now) == 0 {
		return err
	}
	cs, err := kubernetes.NewForConfig(rest.CopyConfig(cfg))
	if err != nil {
		return fmt.Errorf("preparing the volume claim check: %w", err)
	}
	var found []scaledown.StatefulSet
	for key, o := range now {
		if kept(o.GetAnnotations()) { // uninstall goes by the manifest, not the live object
			continue
		}
		s, err := removed(ctx, cs, key, false)
		if err != nil {
			return err
		}
		if s != nil {
			found = append(found, *s)
		}
	}
	return claimsError(found)
}

func claimsError(found []scaledown.StatefulSet) error {
	if len(found) == 0 {
		return nil
	}
	slices.SortFunc(found, func(a, b scaledown.StatefulSet) int {
		return strings.Compare(a.Namespace+"/"+a.Name, b.Namespace+"/"+b.Name)
	})
	return &ClaimsError{StatefulSets: found}
}

// merged is what the live object becomes. An object the release does not have yet but that exists is adopted by Helm
// with the live object as the original, so what the new manifest omits is removed.
func merged(original, modified *unstructured.Unstructured, live *appsv1.StatefulSet) (*appsv1.StatefulSet, error) {
	liveData, err := json.Marshal(live)
	if err != nil {
		return nil, err
	}
	originalData := liveData
	if original != nil {
		if originalData, err = json.Marshal(original.Object); err != nil {
			return nil, err
		}
	}
	modifiedData, err := json.Marshal(modified.Object)
	if err != nil {
		return nil, err
	}
	meta, err := strategicpatch.NewPatchMetaFromStruct(&appsv1.StatefulSet{})
	if err != nil {
		return nil, err
	}
	patch, err := strategicpatch.CreateThreeWayMergePatch(originalData, modifiedData, liveData, meta, true)
	if err != nil {
		return nil, err
	}
	data, err := strategicpatch.StrategicMergePatch(liveData, patch, &appsv1.StatefulSet{})
	if err != nil {
		return nil, err
	}
	out := &appsv1.StatefulSet{}
	return out, json.Unmarshal(data, out)
}

// claimsRenderer runs the check between Helm's render and its first write. It changes nothing in the manifest.
type claimsRenderer struct {
	check claimsCheck
	err   error
}

func (r *claimsRenderer) Run(manifest *bytes.Buffer) (*bytes.Buffer, error) {
	r.err = classify(r.check.check(manifest.String()))
	return manifest, r.err
}
