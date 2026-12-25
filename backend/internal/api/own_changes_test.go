package api

// The changes to Vinaire's own configuration (the clusters it knows, GitOps, sign-in, group rules): who may make them is
// tested in security_test.go; here, that what was made is on record with who made it, and that what fails validation
// changes nothing.

import (
	"context"
	"encoding/pem"
	"net/http"
	"strings"
	"testing"

	"github.com/f1nn17/vinaire/backend/internal/gitops"
	"github.com/f1nn17/vinaire/backend/internal/oidcbroker"
	"k8s.io/client-go/kubernetes/fake"
)

var allVinaireRights = []string{
	"vinaire.io/clusters/create", "vinaire.io/clusters/update", "vinaire.io/clusters/delete",
	"vinaire.io/gitops/create", "vinaire.io/gitops/update", "vinaire.io/gitops/delete",
	"vinaire.io/auth/get", "vinaire.io/auth/create", "vinaire.io/auth/update", "vinaire.io/auth/delete",
}

func TestChangesToTheClusterRegistryAreOnRecordAndValidated(t *testing.T) {
	hs := changeHarness(t, nil)
	hs.api.grant("viewer", allVinaireRights...)
	hs.h.ProvisionAllowInsecure = true
	store := &memClusterStore{}
	hs.home.Removable = false // as a cluster the deployment configures
	hs.h.ClusterStore = store
	edge := newFakeAPI(t)
	// a cluster is told from another by the UID of its kube-system namespace
	for uid, f := range map[string]*fakeAPI{"home-uid": hs.api, "edge-uid": edge} {
		f.canned = map[string]any{"/api/v1/namespaces/kube-system": map[string]any{"apiVersion": "v1", "kind": "Namespace",
			"metadata": map[string]any{"name": "kube-system", "uid": uid}}}
	}
	ca := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: edge.srv.Certificate().Raw}))
	add := map[string]any{"name": "edge", "server": edge.srv.URL, "token": "NEW-CLUSTER-TOKEN", "caData": ca}

	for why, bad := range map[string]map[string]any{
		"a name with a slash":  {"name": "a/b", "server": edge.srv.URL, "token": "t", "caData": ca},
		"plain http":           {"name": "edge", "server": "http://10.0.0.1", "token": "t"},
		"the metadata address": {"name": "edge", "server": "https://169.254.169.254", "token": "t"},
		"no token":             {"name": "edge", "server": edge.srv.URL},
	} {
		if w := hs.post(hs.h.ClusterAdmin().AddCluster, "POST", "viewer", bad); w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", why, w.Code, w.Body)
		}
	}
	if len(store.list) != 0 {
		t.Fatalf("a refused cluster was saved: %d", len(store.list))
	}

	if w := hs.post(hs.h.ClusterAdmin().AddCluster, "POST", "viewer", add); w.Code != http.StatusOK {
		t.Fatalf("add: %d %s", w.Code, w.Body)
	}
	e := hs.assertRecorded(t, "add_cluster", "edge")
	for _, v := range e.Detail {
		if s, ok := v.(string); ok && strings.Contains(s, "NEW-CLUSTER-TOKEN") {
			t.Error("the record carries the cluster's token")
		}
	}

	name := map[string]string{"name": "edge"}
	if w := hs.act(hs.h.ClusterAdmin().SetClusterType, name, `{"type":"mainframe"}`); w.Code != http.StatusBadRequest {
		t.Errorf("an unknown type: %d %s", w.Code, w.Body)
	}
	if w := hs.act(hs.h.ClusterAdmin().SetClusterType, name, `{"type":"k3s"}`); w.Code != http.StatusOK {
		t.Fatalf("type: %d %s", w.Code, w.Body)
	}
	hs.assertRecorded(t, "set_cluster_type", "edge")
	if w := hs.act(hs.h.ClusterAdmin().RemoveCluster, map[string]string{"name": "home"}, ""); w.Code < 400 {
		t.Errorf("a cluster from the configuration was removed: %d %s", w.Code, w.Body)
	}
	if w := hs.act(hs.h.ClusterAdmin().RemoveCluster, name, ""); w.Code != http.StatusOK {
		t.Fatalf("remove: %d %s", w.Code, w.Body)
	}
	hs.assertRecorded(t, "remove_cluster", "edge")
}

func TestGitOpsChangesAreOnRecordAndValidated(t *testing.T) {
	hs := changeHarness(t, nil)
	hs.api.grant("viewer", allVinaireRights...)
	hs.h.ProvisionAllowInsecure = true
	m := gitops.NewManager(newFakeDocs(true), hs.h.Clusters, nil, nil)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	m.Start(ctx)
	hs.h.GitOps = m

	if w := hs.act(hs.h.GitOpsSetMode, nil, `{"mode":"push"}`); w.Code != http.StatusBadRequest {
		t.Errorf("an unknown mode: %d %s", w.Code, w.Body)
	}
	if w := hs.act(hs.h.GitOpsSetMode, nil, `{"mode":"native"}`); w.Code != http.StatusOK {
		t.Fatalf("mode: %d %s", w.Code, w.Body)
	}
	hs.assertRecorded(t, "gitops-mode", "home")
	for why, body := range map[string]string{
		"unknown field": `{"name":"s","shell":"x"}`,
		"not a repo":    `{"name":"s","repoURL":"file:///etc","namespace":"app","applyToken":"t"}`,
	} {
		if w := hs.act(hs.h.GitOpsAddSource, nil, body); w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", why, w.Code, w.Body)
		}
	}
	if w := hs.act(hs.h.GitOpsRemoveSource, map[string]string{"id": "none"}, ""); w.Code != http.StatusNotFound {
		t.Errorf("an unknown source: %d", w.Code)
	}
}

func TestSignInSettingChangesAreOnRecord(t *testing.T) {
	hs := changeHarness(t, nil)
	kc := fakeKeycloakServer(t)
	hs.h.AuthDocs, hs.h.OIDCAllowInsecure, hs.h.ProvisionAllowInsecure = newFakeDocs(true), true, true
	hs.h.BrokerClientset, hs.h.BrokerNamespace = fake.NewSimpleClientset(), "vinaire-users"
	hs.h.GroupRolesEnabled, hs.h.RolePrefix = true, "vinaire"
	hs.api.grant("viewer", allVinaireRights...)

	setup := map[string]any{"keycloakUrl": kc.URL, "adminUser": "admin", "adminPassword": "kc-admin-pass", "allowTokenLogin": true}
	if w := hs.post(hs.h.SignIn().KeycloakSetup, "POST", "viewer", setup); w.Code != http.StatusOK {
		t.Fatalf("setup: %d %s", w.Code, w.Body)
	}
	hs.assertRecorded(t, "keycloak-setup", "vinaire")
	if w := hs.post(hs.h.SignIn().KeycloakTokenLogin, "PUT", "viewer", map[string]bool{"allow": false}); w.Code != http.StatusOK {
		t.Fatalf("token login: %d %s", w.Code, w.Body)
	}
	hs.assertRecorded(t, "keycloak-token-login", "vinaire")
	rules := map[string]any{"rules": []oidcbroker.GroupRule{{Group: "/team/ops", Role: "reader", Namespaces: []string{"apps"}}}}
	if w := hs.post(hs.h.SignIn().GroupRolesPut, "PUT", "viewer", rules); w.Code != http.StatusOK {
		t.Fatalf("group rules: %d %s", w.Code, w.Body)
	}
	hs.assertRecorded(t, "group-roles-update", "")
	if w := hs.post(hs.h.SignIn().KeycloakDisable, "DELETE", "viewer", nil); w.Code != http.StatusOK {
		t.Fatalf("disable: %d %s", w.Code, w.Body)
	}
	e := hs.assertRecorded(t, "keycloak-disable", "vinaire")
	for _, record := range hs.records(t) {
		for _, v := range record.Detail {
			if s, ok := v.(string); ok && strings.Contains(s, "kc-admin-pass") {
				t.Errorf("%s carries the administrator's password", e.Action)
			}
		}
	}
}
