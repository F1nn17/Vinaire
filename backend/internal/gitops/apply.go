package gitops

import (
	"context"
	"errors"
	"fmt"
	"strings"

	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/discovery/cached/memory"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/restmapper"

	"github.com/f1nn17/vinaire/backend/internal/scaledown"
)

const (
	// fieldManager owns what Vinaire's GitOps applied, in server-side-apply terms.
	fieldManager = "vinaire-gitops"
	// SourceLabel marks every object a source applies, so the cluster itself says
	// where an object came from.
	SourceLabel = "vinaire.io/gitops-source"
)

// Applier checks and applies single objects against one cluster. The real one is
// a dynamic client acting as the source's ServiceAccount; tests substitute a fake.
type Applier interface {
	// Check compares an object with the cluster without changing anything.
	Check(ctx context.Context, obj *unstructured.Unstructured) ObjectStatus
	// Apply server-side-applies the object. A StatefulSet whose change would delete volume claims is not applied
	// unless deleteClaims says a person confirmed it: errDeletesClaims.
	Apply(ctx context.Context, obj *unstructured.Unstructured, deleteClaims bool) error
	// Refresh forgets what the cluster's API discovery said, so custom resources
	// whose CRD was just created can be found.
	Refresh()
}

// dynamicApplier implements Applier.
type dynamicApplier struct {
	dyn       dynamic.Interface
	mapper    *restmapper.DeferredDiscoveryRESTMapper
	cache     discovery.CachedDiscoveryInterface
	defaultNS string
	sourceID  string
	force     bool
}

// NewApplier builds an Applier acting as cfg's identity.
func NewApplier(cfg *rest.Config, src Source) (Applier, error) {
	dyn, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("building the dynamic client: %w", err)
	}
	dc, err := discovery.NewDiscoveryClientForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("building the discovery client: %w", err)
	}
	cache := memory.NewMemCacheClient(dc)
	ns := src.Namespace
	if ns == "" {
		ns = "default"
	}
	return &dynamicApplier{
		dyn: dyn, cache: cache, mapper: restmapper.NewDeferredDiscoveryRESTMapper(cache),
		defaultNS: ns, sourceID: src.ID, force: src.Force,
	}, nil
}

func (a *dynamicApplier) Refresh() {
	a.cache.Invalidate()
	a.mapper.Reset()
}

// prepare returns the object as it will be sent: a copy, in the right
// namespace, labelled with its source, without the fields that only the
// cluster may write (a manifest saved with `kubectl get -o yaml` has them).
func (a *dynamicApplier) prepare(obj *unstructured.Unstructured) (*unstructured.Unstructured, dynamic.ResourceInterface, error) {
	gvk := obj.GroupVersionKind()
	mapping, err := a.mapper.RESTMapping(gvk.GroupKind(), gvk.Version)
	if err != nil {
		return nil, nil, a.mappingError(gvk, err)
	}
	u := obj.DeepCopy()
	for _, f := range []string{"status"} {
		delete(u.Object, f)
	}
	unstructured.RemoveNestedField(u.Object, "metadata", "resourceVersion")
	unstructured.RemoveNestedField(u.Object, "metadata", "uid")
	unstructured.RemoveNestedField(u.Object, "metadata", "creationTimestamp")
	unstructured.RemoveNestedField(u.Object, "metadata", "managedFields")
	unstructured.RemoveNestedField(u.Object, "metadata", "selfLink")
	unstructured.RemoveNestedField(u.Object, "metadata", "generation")

	labels := u.GetLabels()
	if labels == nil {
		labels = map[string]string{}
	}
	labels[SourceLabel] = a.sourceID
	u.SetLabels(labels)

	res := a.dyn.Resource(mapping.Resource)
	if mapping.Scope.Name() == meta.RESTScopeNameNamespace {
		ns := u.GetNamespace()
		if ns == "" {
			ns = a.defaultNS
			u.SetNamespace(ns)
		}
		return u, res.Namespace(ns), nil
	}
	u.SetNamespace("")
	return u, res, nil
}

// mappingError says why an object's kind couldn't be found: the cluster doesn't serve it, or it couldn't be asked.
func (a *dynamicApplier) mappingError(gvk schema.GroupVersionKind, err error) error {
	unknown := meta.IsNoMatchError(err)
	if unknown {
		// The mapper leaves out a group that failed to answer, so its kinds look unknown: ask for the group itself.
		_, asked := a.cache.ServerResourcesForGroupVersion(gvk.GroupVersion().String())
		if asked != nil && !errors.Is(asked, memory.ErrCacheNotFound) && !apierrors.IsNotFound(asked) {
			unknown, err = false, asked
		}
	}
	if unknown {
		return &applyError{msg: fmt.Sprintf("the cluster doesn't serve %s: %v", gvk, err), cause: causeUnknownKind}
	}
	return &applyError{msg: fmt.Sprintf("couldn't ask the cluster whether it serves %s: %v", gvk, err),
		reason: errorKind(err), cause: causeDiscovery}
}

func statusOf(obj *unstructured.Unstructured, state, msg string) ObjectStatus {
	ref := refOf(obj)
	return ObjectStatus{ObjectRef: ref, State: state, Message: msg}
}

func (a *dynamicApplier) patchOptions(dryRun bool) metav1.PatchOptions {
	f := a.force
	opts := metav1.PatchOptions{FieldManager: fieldManager, Force: &f}
	if dryRun {
		opts.DryRun = []string{metav1.DryRunAll}
	}
	return opts
}

// Check: not found = Missing; otherwise a server-side dry-run apply, and the
// object it would produce is compared with the live one. Comparing like this
// (rather than the manifest with the live object) is what lets the API server do
// the work of defaulting, merging and ownership, so a field the server fills in
// doesn't read as drift. A dry-run never changes the stored object, so its
// resourceVersion is the live one either way: the content is what is compared.
func (a *dynamicApplier) Check(ctx context.Context, obj *unstructured.Unstructured) ObjectStatus {
	u, res, err := a.prepare(obj)
	if err != nil {
		st := statusOf(obj, StateError, err.Error())
		var refused *applyError
		if errors.As(err, &refused) {
			st.reason, st.cause = refused.reason, refused.cause
		}
		return st
	}
	st := statusOf(u, StateError, "")
	live, err := res.Get(ctx, u.GetName(), metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
		st.State = StateMissing
		return st
	case err != nil:
		st.Message, st.reason, st.cause = apiMessage(err), errorKind(err), causeSummary(err)
		return st
	}
	body, err := u.MarshalJSON()
	if err != nil {
		st.Message = err.Error()
		return st
	}
	dry, err := res.Patch(ctx, u.GetName(), types.ApplyPatchType, body, a.patchOptions(true))
	switch {
	case apierrors.IsConflict(err):
		st.State, st.reason, st.cause = StateOutOfSync, errorKind(err), causeSummary(err)
		st.Message = apiMessage(err) + " — enable \"take over\" on the source to let it adopt those fields"
		return st
	case err != nil:
		st.Message, st.reason, st.cause = apiMessage(err), errorKind(err), causeSummary(err)
		return st
	}
	if sameContent(live, dry) {
		st.State = StateSynced
		return st
	}
	st.State = StateOutOfSync
	n, deletes, err := claimsDeleted(live, dry)
	switch {
	case err != nil: // cannot tell: not applied
		st.State, st.Message = StateError, "couldn't check what happens to the volume claims: "+err.Error()
	case deletes:
		st.DeletesClaimsAt = &n
		st.Message = claimsHeldMessage
	}
	return st
}

const claimsHeldMessage = "waits for a person: applying removes pods and deletes their volume claims (PVC). Use Sync now and confirm."

// errDeletesClaims is why an Apply did nothing: the change would delete volume claims and nobody said yes.
var errDeletesClaims = errors.New(claimsHeldMessage)

func isStatefulSet(o *unstructured.Unstructured) bool {
	gvk := o.GroupVersionKind()
	return gvk.Group == "apps" && gvk.Kind == "StatefulSet"
}

// claimsDeleted compares the live StatefulSet with what the server says the apply would make of it.
func claimsDeleted(live, dry *unstructured.Unstructured) (int32, bool, error) {
	if !isStatefulSet(live) {
		return 0, false, nil
	}
	return scaledown.DeletesClaimsObjects(live.Object, dry.Object)
}

// sameContent reports whether applying would leave the object as it is, ignoring
// what only the server writes: bookkeeping metadata and status.
func sameContent(live, dry *unstructured.Unstructured) bool {
	return apiequality.Semantic.DeepEqual(normalized(live), normalized(dry))
}

func normalized(o *unstructured.Unstructured) map[string]any {
	c := o.DeepCopy()
	delete(c.Object, "status")
	for _, f := range []string{"resourceVersion", "managedFields", "generation", "selfLink"} {
		unstructured.RemoveNestedField(c.Object, "metadata", f)
	}
	return c.Object
}

func (a *dynamicApplier) Apply(ctx context.Context, obj *unstructured.Unstructured, deleteClaims bool) error {
	u, res, err := a.prepare(obj)
	if err != nil {
		return err
	}
	body, err := u.MarshalJSON()
	if err != nil {
		return err
	}
	// Looked at again right before the write: the object may have changed since Check, or appeared.
	if isStatefulSet(u) && !deleteClaims {
		if err := a.refuseIfClaimsDeleted(ctx, res, u.GetName(), body); err != nil {
			return err
		}
	}
	if _, err := res.Patch(ctx, u.GetName(), types.ApplyPatchType, body, a.patchOptions(false)); err != nil {
		msg := apiMessage(err)
		if apierrors.IsConflict(err) && !a.force {
			msg += " — enable \"take over\" on the source to let it overwrite fields other tools changed"
		}
		return &applyError{msg: msg, reason: errorKind(err), cause: causeSummary(err)}
	}
	return nil
}

// applyError is an object that couldn't be written: the explanation, its kind and its cause in fixed words.
type applyError struct {
	msg    string
	reason metav1.StatusReason
	cause  string
}

func (e *applyError) Error() string { return e.msg }

func (a *dynamicApplier) refuseIfClaimsDeleted(ctx context.Context, res dynamic.ResourceInterface, name string, body []byte) error {
	live, err := res.Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil // it is created: there is nothing to remove
	}
	if err != nil {
		return &applyError{msg: "not applied, the volume claims couldn't be checked: " + apiMessage(err), reason: errorKind(err), cause: causeSummary(err)}
	}
	dry, err := res.Patch(ctx, name, types.ApplyPatchType, body, a.patchOptions(true))
	if err != nil {
		return &applyError{msg: "not applied, the volume claims couldn't be checked: " + apiMessage(err), reason: errorKind(err), cause: causeSummary(err)}
	}
	_, deletes, err := claimsDeleted(live, dry)
	if err != nil {
		return fmt.Errorf("not applied, the volume claims couldn't be checked: %w", err)
	}
	if deletes {
		return errDeletesClaims
	}
	return nil
}

// apiMessage is the API server's own explanation, without client-go's wrapping.
func apiMessage(err error) string {
	var st apierrors.APIStatus
	if errors.As(err, &st) {
		if m := st.Status().Message; m != "" {
			return m
		}
	}
	return strings.TrimSpace(err.Error())
}
