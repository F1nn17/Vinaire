package api

// Every read page over a cluster that refuses the caller says so: the list isn't empty, made up or read with Vinaire's
// own identity.

import (
	"net/http"
	"testing"
)

func TestAReadPageOfAClusterThatRefusesIsA403(t *testing.T) {
	hs := newHarness(t, "token")
	hs.api.refuse = true
	for name, page := range map[string]http.HandlerFunc{
		"configmaps": hs.h.ConfigMaps, "ingresses": hs.h.Ingresses, "crds": hs.h.CRDs, "detected apps": hs.h.DetectedApps,
		"namespaces": hs.h.Namespaces, "deployments": hs.h.Deployments, "statefulsets": hs.h.StatefulSets,
		"daemonsets": hs.h.DaemonSets, "jobs": hs.h.Jobs, "secrets": hs.h.Secrets, "claims": hs.h.PersistentVolumeClaims,
		"volumes": hs.h.PersistentVolumes, "storage classes": hs.h.StorageClasses, "roles": hs.h.Roles,
		"cluster roles": hs.h.ClusterRoles, "role bindings": hs.h.RoleBindings, "cluster role bindings": hs.h.ClusterRoleBindings,
		"service accounts": hs.h.ServiceAccounts, "events": hs.h.Events, "logs status": hs.h.LoggingStatus,
	} {
		if w := hs.call(page, "GET", "viewer"); w.Code != http.StatusForbidden {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
		if w := hs.call(page, "GET", ""); w.Code != http.StatusUnauthorized {
			t.Errorf("%s with no session: %d", name, w.Code)
		}
	}
}

func TestAReadPageOfAnEmptyClusterAnswers(t *testing.T) {
	hs := newHarness(t, "token")
	for name, page := range map[string]http.HandlerFunc{
		"configmaps": hs.h.ConfigMaps, "ingresses": hs.h.Ingresses, "detected apps": hs.h.DetectedApps,
		"claims": hs.h.PersistentVolumeClaims, "volumes": hs.h.PersistentVolumes, "storage classes": hs.h.StorageClasses,
		"events": hs.h.Events, "logs status": hs.h.LoggingStatus, "logs plan": hs.h.LoggingPlan,
		"dashboard": hs.h.DashboardSummary, "gitops": hs.h.GitOpsOverview,
	} {
		if w := hs.call(page, "GET", "viewer"); w.Code != http.StatusOK {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
}
