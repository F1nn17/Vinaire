package api

import (
	"context"
	"net/http"

	"github.com/f1nn17/vinaire/backend/internal/api/clusteradmin"
)

// ClusterAdmin are the handlers of the cluster registry's routes (internal/api/clusteradmin). Call it once the Handler is
// configured.
func (h *Handler) ClusterAdmin() *clusteradmin.Handler {
	var forget func(ctx context.Context, name string)
	if h.GitOps != nil {
		forget = h.GitOps.ForgetCluster
	}
	return clusteradmin.New(clustersHost{areaHost{h}}, clusteradmin.Config{
		Registry: h.Clusters, Store: h.ClusterStore, Provisions: h.Provisions, SSHDial: h.SSHDial,
		DiscoveryPaths: h.DiscoveryPaths, ForgetCluster: forget,
		MaxStaleness: h.ConfigMaxStaleness, Now: h.cfgsync.clock, State: &h.clusterState,
	})
}

// clustersHost is this package as internal/api/clusteradmin sees it.
type clustersHost struct{ areaHost }

func (a clustersHost) RequireRight(w http.ResponseWriter, r *http.Request, resource, verb string) bool {
	return a.h.requireVinaireRight(w, r, resource, verb)
}

func (a clustersHost) SecureTransport(w http.ResponseWriter, r *http.Request) bool {
	return a.h.requireSecureTransport(w, r)
}

func (clustersHost) Owner(r *http.Request) string { return ownerKey(r) }

func (a clustersHost) Warn(key, msg string, args ...any) { a.h.warnEvery(key, msg, args...) }
