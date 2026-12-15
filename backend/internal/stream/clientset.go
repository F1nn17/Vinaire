package stream

import (
	"fmt"

	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/f1nn17/vinaire/backend/internal/authn"
	"github.com/f1nn17/vinaire/backend/internal/clusters"
)

// clientsetFor resolves clusterName (Roadmap Phase 11; "" = the registry's
// default cluster) and returns the clientset sess should use against it —
// the entry's own backend-credentialed Clientset in authn.ModeDisabled, or
// one built from sess's own K8s token otherwise (Roadmap Phase 10), mirroring
// internal/api.Handler.resolveCluster for the WebSocket handlers, which
// can't reuse that method directly since they don't go through a plain
// http.Handler chain.
func clientsetFor(registry *clusters.Registry, auth *authn.Manager, sess *authn.Session, clusterName string) (*kubernetes.Clientset, error) {
	cs, _, err := clientsetAndEntryFor(registry, auth, sess, clusterName)
	return cs, err
}

// clientsetAndEntryFor also returns the registry entry the clientset was built from, so a stream can be bound to
// exactly that entry (see streamCheck) instead of looking the name up again later.
func clientsetAndEntryFor(registry *clusters.Registry, auth *authn.Manager, sess *authn.Session, clusterName string) (*kubernetes.Clientset, *clusters.Entry, error) {
	entry, ok := registry.Resolve(clusterName)
	if !ok {
		return nil, nil, fmt.Errorf("unknown cluster %q", clusterName)
	}
	if entry == nil || entry.Clientset == nil {
		return nil, nil, fmt.Errorf("kubernetes client unavailable")
	}
	if auth.Mode == authn.ModeDisabled {
		return entry.Clientset, entry, nil
	}
	token, err := auth.TokenForCluster(sess, entry.Name)
	if err != nil {
		return nil, nil, err
	}
	cs, err := entry.ClientsetForToken(token)
	if err != nil {
		return nil, nil, err
	}
	return cs, entry, nil
}

// restConfigFor is clientsetFor's counterpart for callers that need the
// *rest.Config itself (internal/stream's exec bridge, for
// remotecommand.NewSPDYExecutor) rather than a Clientset built from it.
func restConfigFor(registry *clusters.Registry, auth *authn.Manager, sess *authn.Session, clusterName string) (*clusters.Entry, *rest.Config, error) {
	entry, ok := registry.Resolve(clusterName)
	if !ok {
		return nil, nil, fmt.Errorf("unknown cluster %q", clusterName)
	}
	if entry == nil || entry.Clientset == nil {
		return nil, nil, fmt.Errorf("kubernetes client unavailable")
	}
	if auth.Mode == authn.ModeDisabled {
		return entry, entry.RESTConfig, nil
	}
	token, err := auth.TokenForCluster(sess, entry.Name)
	if err != nil {
		return nil, nil, err
	}
	return entry, entry.RESTConfigForToken(token), nil
}
