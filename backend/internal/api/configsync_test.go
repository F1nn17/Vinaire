package api

import (
	"bytes"
	"context"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/f1nn17/vinaire/backend/internal/clusters"
)

// Roadmap Phase 116: two replicas (two Handlers, each with its own Manager and cluster registry) over one saved
// document / registry. What one changes, the other applies when it re-reads the store.

// replica builds one more Vinaire process over the shared stores.
func replica(t *testing.T, docs clusters.DocStore, store clusters.Store) *harness {
	t.Helper()
	hs := newHarness(t, "token")
	hs.home.Removable = false // the deployment's own cluster, as in production
	hs.h.AuthDocs, hs.h.ClusterStore = docs, store
	hs.h.OIDCAllowInsecure, hs.h.ProvisionAllowInsecure = true, true
	hs.h.BrokerClientset, hs.h.BrokerNamespace = fake.NewSimpleClientset(), "vinaire-users"
	hs.api.grant("admin", "vinaire.io/auth/create", "vinaire.io/auth/get", "vinaire.io/auth/update", "vinaire.io/auth/delete",
		"vinaire.io/clusters/update", "vinaire.io/clusters/delete")
	return hs
}

func (hs *harness) pastedTokenLogin(token string) int {
	r := httptest.NewRequest("POST", "https://vinaire.example.com/api/v1/auth/login", bytes.NewReader([]byte(`{"token":"`+token+`"}`)))
	w := httptest.NewRecorder()
	hs.mgr.HandleTokenLogin(w, r)
	return w.Code
}

func TestTokenLoginAndKeycloakSwitchedOffOnOneReplicaAreOffOnTheOtherToo(t *testing.T) {
	ctx := context.Background()
	kc := fakeKeycloakServer(t)
	docs := newFakeDocs(true)
	a, b := replica(t, docs, nil), replica(t, docs, nil)
	body := map[string]any{"keycloakUrl": kc.URL, "adminUser": "admin", "adminPassword": "kc-admin-pass", "allowTokenLogin": true}
	if w := a.post(a.h.KeycloakSetup, "POST", "admin", body); w.Code != http.StatusOK {
		t.Fatalf("setup on a: %d %s", w.Code, w.Body)
	}

	// Keycloak sign-in set up on a reaches b
	if o, _ := b.mgr.SignInMethods(); o {
		t.Fatal("b knew about the sign-in before it re-read the saved settings")
	}
	b.h.ReconcileConfig(ctx)
	if o, tk := b.mgr.SignInMethods(); !o || !tk {
		t.Fatalf("b after reading the settings: oidc=%v token=%v", o, tk)
	}
	if b.mgr.IdentityBroker() == nil {
		t.Error("the broker did not follow the setting")
	}

	// pasting a token switched off on a: b must refuse a pasted token once it has re-read
	if w := a.post(a.h.KeycloakTokenLogin, "PUT", "admin", map[string]bool{"allow": false}); w.Code != http.StatusOK {
		t.Fatalf("token-login off on a: %d %s", w.Code, w.Body)
	}
	if _, tk := a.mgr.SignInMethods(); tk {
		t.Fatal("a still allows a pasted token")
	}
	if _, tk := b.mgr.SignInMethods(); !tk {
		t.Fatal("b should still be open before its next read (the premise of this test)")
	}
	b.h.ReconcileConfig(ctx)
	if _, tk := b.mgr.SignInMethods(); tk {
		t.Fatal("b still accepts a pasted token after the setting was turned off elsewhere")
	}
	if code := b.pastedTokenLogin("any-token"); code != http.StatusForbidden {
		t.Errorf("a pasted token on b: %d, want 403", code)
	}
	// and nothing re-opens it just by reading again
	b.h.ReconcileConfig(ctx)
	if _, tk := b.mgr.SignInMethods(); tk {
		t.Fatal("reading again re-opened token sign-in")
	}

	// Keycloak removed on a: b stops using it, and pasting a token is the way in again
	if w := a.post(a.h.KeycloakDisable, "DELETE", "admin", nil); w.Code != http.StatusOK {
		t.Fatalf("disable on a: %d %s", w.Code, w.Body)
	}
	if o, _ := b.mgr.SignInMethods(); !o {
		t.Fatal("premise: b still runs Keycloak until it re-reads")
	}
	b.h.ReconcileConfig(ctx)
	if o, tk := b.mgr.SignInMethods(); o || !tk {
		t.Fatalf("b after Keycloak was removed elsewhere: oidc=%v token=%v", o, tk)
	}
	if b.mgr.IdentityBroker() != nil {
		t.Error("the broker outlived the setting on b")
	}
}

// failing to read the saved settings must not change what is running (never to "no sign-in")
type failingDocs struct {
	*fakeDocs
	fail bool
}

func (f *failingDocs) LoadDoc(ctx context.Context, name string) ([]byte, error) {
	if f.fail {
		return nil, errors.New("the Secret can't be read")
	}
	return f.fakeDocs.LoadDoc(ctx, name)
}

func TestAnUnreadableSettingsStoreKeepsTheSignInRunning(t *testing.T) {
	ctx := context.Background()
	kc := fakeKeycloakServer(t)
	docs := &failingDocs{fakeDocs: newFakeDocs(true)}
	a, b := replica(t, docs, nil), replica(t, docs, nil)
	body := map[string]any{"keycloakUrl": kc.URL, "adminUser": "admin", "adminPassword": "kc-admin-pass", "allowTokenLogin": false}
	if w := a.post(a.h.KeycloakSetup, "POST", "admin", body); w.Code != http.StatusOK {
		t.Fatalf("setup: %d %s", w.Code, w.Body)
	}
	b.h.ReconcileConfig(ctx)
	if _, tk := b.mgr.SignInMethods(); tk {
		t.Fatal("premise: token sign-in is off on b")
	}
	docs.fail = true
	b.h.ReconcileConfig(ctx)
	if o, tk := b.mgr.SignInMethods(); !o || tk {
		t.Fatalf("a failed read changed the sign-in: oidc=%v token=%v", o, tk)
	}
}

func (hs *harness) removeCluster(token, name string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("DELETE", "/x", nil)
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("name", name)
	r = r.WithContext(context.WithValue(r.Context(), chi.RouteCtxKey, rctx))
	r.AddCookie(&http.Cookie{Name: "vinaire_session", Value: "sess-" + token})
	w := httptest.NewRecorder()
	hs.mgr.Middleware(http.HandlerFunc(hs.h.RemoveCluster)).ServeHTTP(w, r)
	return w
}

func TestClustersAddedRotatedAndRemovedOnOneReplicaFollowOnTheOther(t *testing.T) {
	ctx := context.Background()
	store := &memClusterStore{}
	a, b := replica(t, newFakeDocs(true), store), replica(t, newFakeDocs(true), store)
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: a.api.srv.Certificate().Raw})
	sc := clusters.StoredCluster{Name: "edge", Server: a.api.srv.URL, Token: "OLD-TOKEN-VALUE", CAData: string(ca), Origin: clusters.OriginToken}

	// added on a (what registerCluster does after its checks)
	entry, err := clusters.EntryFromStored(sc)
	if err != nil {
		t.Fatal(err)
	}
	a.h.Clusters.AddDynamic(entry)
	if err := clusters.UpdateRegistry(ctx, store, func(l []clusters.StoredCluster) ([]clusters.StoredCluster, error) { return append(l, sc), nil }); err != nil {
		t.Fatal(err)
	}
	if _, ok := b.h.Clusters.Get("edge"); ok {
		t.Fatal("premise: b does not know the cluster yet")
	}
	b.h.ReconcileConfig(ctx)
	live, ok := b.h.Clusters.Get("edge")
	if !ok || !live.Removable || live.RESTConfig.BearerToken != "OLD-TOKEN-VALUE" {
		t.Fatalf("a cluster added on a did not appear on b: %+v", live)
	}
	if _, ok := b.h.Clusters.Get("home"); !ok {
		t.Fatal("the deployment's own cluster was touched")
	}
	// unchanged: not rebuilt (its informers are not disturbed)
	b.h.ReconcileConfig(ctx)
	if again, _ := b.h.Clusters.Get("edge"); again != live {
		t.Error("an unchanged cluster was rebuilt")
	}

	// credentials rotated on a (the real handler): b must use the new token and drop the old clients
	if w := a.rotate("admin", "edge", map[string]string{"token": "NEW-TOKEN-VALUE"}); w.Code != http.StatusOK {
		t.Fatalf("rotate: %d %s", w.Code, w.Body)
	}
	if now, _ := b.h.Clusters.Get("edge"); now.RESTConfig.BearerToken != "OLD-TOKEN-VALUE" {
		t.Fatal("premise: b still has the old token until it re-reads")
	}
	b.h.ReconcileConfig(ctx)
	if now, _ := b.h.Clusters.Get("edge"); now == live || now.RESTConfig.BearerToken != "NEW-TOKEN-VALUE" {
		t.Fatal("a credential replaced on a keeps working on b")
	}

	// removed on a (the real handler): gone on b, the deployment's own cluster stays
	if w := a.removeCluster("admin", "edge"); w.Code != http.StatusOK {
		t.Fatalf("remove: %d %s", w.Code, w.Body)
	}
	b.h.ReconcileConfig(ctx)
	if _, ok := b.h.Clusters.Get("edge"); ok {
		t.Fatal("a cluster removed on a is still usable on b")
	}
	if _, ok := b.h.Clusters.Get("home"); !ok {
		t.Fatal("the deployment's own cluster was removed")
	}
}

type failingClusterStore struct {
	*memClusterStore
	fail bool
}

func (f *failingClusterStore) Load(ctx context.Context) ([]clusters.StoredCluster, error) {
	if f.fail {
		return nil, errors.New("the Secret can't be read")
	}
	return f.memClusterStore.Load(ctx)
}

func TestAnUnreadableRegistryDoesNotWipeTheClusters(t *testing.T) {
	ctx := context.Background()
	store := &failingClusterStore{memClusterStore: &memClusterStore{}}
	b := replica(t, newFakeDocs(true), store)
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: b.api.srv.Certificate().Raw})
	sc := clusters.StoredCluster{Name: "edge", Server: b.api.srv.URL, Token: "T", CAData: string(ca)}
	_ = store.Save(ctx, []clusters.StoredCluster{sc})
	b.h.ReconcileConfig(ctx)
	if _, ok := b.h.Clusters.Get("edge"); !ok {
		t.Fatal("premise: edge is live")
	}
	store.fail = true
	b.h.ReconcileConfig(ctx)
	if _, ok := b.h.Clusters.Get("edge"); !ok {
		t.Fatal("a failed read removed a cluster")
	}
	// an empty-but-readable registry is the truth, though
	store.fail = false
	_ = store.Save(ctx, nil)
	b.h.ReconcileConfig(ctx)
	if _, ok := b.h.Clusters.Get("edge"); ok {
		t.Fatal("a cluster that is no longer saved stayed live")
	}
}
