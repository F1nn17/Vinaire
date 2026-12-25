package api

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/f1nn17/vinaire/backend/internal/clusters"
)

// Roadmap Phase 116: two replicas (two Handlers, each with its own Manager and cluster registry) over one saved
// document / registry. What one changes, the other applies when it re-reads the store.

// authDocName is where internal/api/signin keeps the sign-in settings.
const authDocName = "auth-oidc"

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
	if w := a.post(a.h.SignIn().KeycloakSetup, "POST", "admin", body); w.Code != http.StatusOK {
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
	if w := a.post(a.h.SignIn().KeycloakTokenLogin, "PUT", "admin", map[string]bool{"allow": false}); w.Code != http.StatusOK {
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
	if w := a.post(a.h.SignIn().KeycloakDisable, "DELETE", "admin", nil); w.Code != http.StatusOK {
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
	if w := a.post(a.h.SignIn().KeycloakSetup, "POST", "admin", body); w.Code != http.StatusOK {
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
	hs.mgr.Middleware(http.HandlerFunc(hs.h.ClusterAdmin().RemoveCluster)).ServeHTTP(w, r)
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

// ---- VNR-12: a disabled pasted-token sign-in fails closed ------------------------------------------------------

// setUpOnA saves a Keycloak sign-in through replica a with pasting a token turned off, then takes Keycloak away.
func setUpKeycloakWithoutTokenLogin(t *testing.T, docs clusters.DocStore) (kc *httptest.Server, a *harness) {
	t.Helper()
	kc = fakeKeycloakServer(t)
	a = replica(t, docs, nil)
	body := map[string]any{"keycloakUrl": kc.URL, "adminUser": "admin", "adminPassword": "kc-admin-pass", "allowTokenLogin": false}
	if w := a.post(a.h.SignIn().KeycloakSetup, "POST", "admin", body); w.Code != http.StatusOK {
		t.Fatalf("setup: %d %s", w.Code, w.Body)
	}
	return kc, a
}

func (hs *harness) authConfig() map[string]any {
	w := httptest.NewRecorder()
	hs.mgr.HandleConfig(w, httptest.NewRequest("GET", "/api/v1/auth/config", nil))
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return out
}

func TestADisabledTokenLoginStaysOffOnAReplicaThatCannotReachKeycloak(t *testing.T) {
	ctx := context.Background()
	docs := newFakeDocs(true)
	kc, _ := setUpKeycloakWithoutTokenLogin(t, docs)
	kc.Close() // Keycloak is not reachable from the replicas that start now
	b := replica(t, docs, nil)
	b.h.ReconcileConfig(ctx)
	if o, tk := b.mgr.SignInMethods(); o || tk {
		t.Fatalf("oidc=%v token=%v: the saved policy (token login off) must hold while Keycloak cannot be switched on", o, tk)
	}
	if code := b.pastedTokenLogin("any-token"); code != http.StatusForbidden {
		t.Fatalf("a pasted token: %d, want 403", code)
	}
	cfg := b.authConfig()
	if cfg["tokenLoginBlockedByPolicy"] != true || cfg["tokenLogin"] != false || cfg["oidc"] != false {
		t.Fatalf("the sign-in page cannot tell why: %v", cfg)
	}
	w := httptest.NewRecorder()
	b.mgr.HandleTokenLogin(w, httptest.NewRequest("POST", "https://vinaire.example.com/api/v1/auth/login", bytes.NewReader([]byte(`{"token":"x"}`))))
	if !bytes.Contains(w.Body.Bytes(), []byte("Keycloak is not reachable from this replica")) {
		t.Errorf("the refusal does not say why: %s", w.Body)
	}
	// reading again changes nothing, and a failed switch-on is not retried into an open door
	b.h.ReconcileConfig(ctx)
	if _, tk := b.mgr.SignInMethods(); tk {
		t.Fatal("reading again re-opened token sign-in")
	}
}

func TestADisabledTokenLoginStaysOffAfterARestartWhileKeycloakIsDown(t *testing.T) {
	docs := newFakeDocs(true)
	kc, _ := setUpKeycloakWithoutTokenLogin(t, docs)
	kc.Close()
	c := replica(t, docs, nil) // a fresh process: RestoreOIDC runs before the first reconcile pass
	c.h.SignIn().RestoreOIDC(context.Background())
	if o, tk := c.mgr.SignInMethods(); o || tk {
		t.Fatalf("after a restart: oidc=%v token=%v", o, tk)
	}
	if code := c.pastedTokenLogin("any-token"); code != http.StatusForbidden {
		t.Fatalf("a pasted token: %d, want 403", code)
	}
}

func TestBreakGlassAllowsAPastedTokenDespiteThePolicy(t *testing.T) {
	docs := newFakeDocs(true)
	kc, _ := setUpKeycloakWithoutTokenLogin(t, docs)
	kc.Close()
	b := replica(t, docs, nil)
	b.mgr.BreakGlassTokenLogin = true
	b.h.ReconcileConfig(context.Background())
	if _, tk := b.mgr.SignInMethods(); !tk {
		t.Fatal("break-glass did not open token sign-in")
	}
	if code := b.pastedTokenLogin("any-token"); code == http.StatusForbidden {
		t.Fatalf("a pasted token was refused with break-glass on: %d", code)
	}
	if b.authConfig()["tokenLoginBlockedByPolicy"] == true {
		t.Error("the page says it is blocked though break-glass is on")
	}
}

func TestAnUnreadableOrUnparsableDocumentKeepsTheLastTokenPolicy(t *testing.T) {
	ctx := context.Background()
	inner := newFakeDocs(true)
	docs := &failingDocs{fakeDocs: inner}
	kc, _ := setUpKeycloakWithoutTokenLogin(t, docs)
	kc.Close()
	b := replica(t, docs, nil)
	b.h.ReconcileConfig(ctx)
	docs.fail = true
	b.h.ReconcileConfig(ctx)
	if _, tk := b.mgr.SignInMethods(); tk {
		t.Fatal("an unreadable Secret opened token sign-in")
	}
	docs.fail = false
	_ = inner.SaveDoc(ctx, authDocName, []byte("{not json"))
	b.h.ReconcileConfig(ctx)
	if _, tk := b.mgr.SignInMethods(); tk {
		t.Fatal("an unparsable document opened token sign-in")
	}
}

func TestRemovingTheKeycloakSettingsLiftsThePolicyEvenWhileKeycloakIsDown(t *testing.T) {
	ctx := context.Background()
	docs := newFakeDocs(true)
	kc, a := setUpKeycloakWithoutTokenLogin(t, docs)
	b := replica(t, docs, nil)
	kc.Close()
	b.h.ReconcileConfig(ctx)
	if _, tk := b.mgr.SignInMethods(); tk {
		t.Fatal("premise: token login is closed on b")
	}
	if w := a.post(a.h.SignIn().KeycloakDisable, "DELETE", "admin", nil); w.Code != http.StatusOK {
		t.Fatalf("disable: %d %s", w.Code, w.Body)
	}
	b.h.ReconcileConfig(ctx)
	if _, tk := b.mgr.SignInMethods(); !tk {
		t.Fatal("removing the settings must make pasting a token the way in again")
	}
}

func TestTurningTokenLoginOffStillNeedsKeycloakOn(t *testing.T) {
	b := replica(t, newFakeDocs(true), nil)
	if err := b.mgr.SetTokenLogin(false); err == nil {
		t.Fatal("turning token login off with no Keycloak would lock everybody out")
	}
}

// ---- VAI-07: bounded freshness of the applied settings -----------------------------------------------------------

type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time { return c.t }

func withClock(hs *harness, limit time.Duration) *fakeClock {
	c := &fakeClock{t: time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)}
	hs.h.cfgsync.now = c.now
	hs.h.ConfigMaxStaleness = limit
	if limit > 0 {
		hs.mgr.SettingsStale = hs.h.ConfigStale
	}
	return c
}

func (hs *harness) oidcLoginCode() int {
	w := httptest.NewRecorder()
	hs.mgr.HandleOIDCLogin(w, httptest.NewRequest("GET", "/api/v1/auth/oidc/login", nil))
	return w.Code
}

func TestAReplicaThatCannotReadTheSettingsGoesStaleRefusesNewSignInsAndRecovers(t *testing.T) {
	ctx := context.Background()
	kc := fakeKeycloakServer(t)
	inner := newFakeDocs(true)
	docs := &failingDocs{fakeDocs: inner}
	a, b := replica(t, docs, nil), replica(t, docs, nil)
	clk := withClock(b, time.Minute)
	body := map[string]any{"keycloakUrl": kc.URL, "adminUser": "admin", "adminPassword": "kc-admin-pass", "allowTokenLogin": true}
	if w := a.post(a.h.SignIn().KeycloakSetup, "POST", "admin", body); w.Code != http.StatusOK {
		t.Fatalf("setup: %d %s", w.Code, w.Body)
	}
	b.h.ReconcileConfig(ctx)
	if _, stale := b.h.ConfigFreshness(); stale {
		t.Fatal("stale right after a good pass")
	}
	// the policy changes on a while b cannot read
	if w := a.post(a.h.SignIn().KeycloakTokenLogin, "PUT", "admin", map[string]bool{"allow": false}); w.Code != http.StatusOK {
		t.Fatalf("token-login off on a: %d %s", w.Code, w.Body)
	}
	docs.fail = true
	clk.t = clk.t.Add(30 * time.Second)
	b.h.ReconcileConfig(ctx)
	if _, stale := b.h.ConfigFreshness(); stale {
		t.Fatal("stale before the limit")
	}
	if _, tk := b.mgr.SignInMethods(); !tk {
		t.Fatal("premise: b still has the old policy")
	}
	clk.t = clk.t.Add(40 * time.Second) // 70 s without a good pass
	b.h.ReconcileConfig(ctx)
	if _, stale := b.h.ConfigFreshness(); !stale {
		t.Fatal("not stale past the limit")
	}
	if code := b.pastedTokenLogin("any-token"); code != http.StatusServiceUnavailable {
		t.Errorf("token login on a stale replica: %d, want 503", code)
	}
	if code := b.oidcLoginCode(); code != http.StatusServiceUnavailable {
		t.Errorf("oidc login on a stale replica: %d, want 503", code)
	}
	if b.authConfig()["settingsStale"] != true {
		t.Error("the auth config does not say the replica is stale")
	}
	// the store is readable again: the next pass recovers by itself and the new policy arrives
	docs.fail = false
	b.h.ReconcileConfig(ctx)
	if _, stale := b.h.ConfigFreshness(); stale {
		t.Fatal("did not recover")
	}
	if code := b.pastedTokenLogin("any-token"); code != http.StatusForbidden {
		t.Errorf("after recovery the new policy (token off) must hold: %d", code)
	}
	if code := b.oidcLoginCode(); code == http.StatusServiceUnavailable {
		t.Error("oidc login still refused after recovery")
	}
}

func TestWithoutALimitTheReplicaNeverGoesStale(t *testing.T) {
	ctx := context.Background()
	docs := &failingDocs{fakeDocs: newFakeDocs(true), fail: true}
	b := replica(t, docs, nil)
	clk := withClock(b, 0)
	b.h.ReconcileConfig(ctx)
	clk.t = clk.t.Add(48 * time.Hour)
	b.h.ReconcileConfig(ctx)
	if _, stale := b.h.ConfigFreshness(); stale {
		t.Fatal("stale with no limit configured")
	}
	if code := b.pastedTokenLogin("any-token"); code == http.StatusServiceUnavailable {
		t.Fatal("a login was refused with no limit configured")
	}
}

func TestTheStartCountsAsFreshButNotForever(t *testing.T) {
	b := replica(t, newFakeDocs(true), nil)
	clk := withClock(b, time.Minute)
	if last, stale := b.h.ConfigFreshness(); stale || !last.Equal(clk.t) {
		t.Fatalf("a replica that just started: %v %v", last, stale)
	}
	clk.t = clk.t.Add(30 * time.Second)
	if _, stale := b.h.ConfigFreshness(); stale {
		t.Fatal("stale inside the first minute")
	}
	clk.t = clk.t.Add(time.Minute) // no pass ever ran
	if _, stale := b.h.ConfigFreshness(); !stale {
		t.Fatal("a replica that never completed a pass must go stale")
	}
}

func TestASavedKeycloakThatCannotBeSwitchedOnCountsAsStale(t *testing.T) {
	ctx := context.Background()
	docs := newFakeDocs(true)
	kc, _ := setUpKeycloakWithoutTokenLogin(t, docs)
	kc.Close()
	b := replica(t, docs, nil)
	clk := withClock(b, time.Minute)
	b.h.ReconcileConfig(ctx)
	if _, stale := b.h.ConfigFreshness(); stale {
		t.Fatal("grace at the start")
	}
	clk.t = clk.t.Add(2 * time.Minute)
	b.h.ReconcileConfig(ctx)
	if _, stale := b.h.ConfigFreshness(); !stale {
		t.Fatal("a setting that cannot be applied is not fresh")
	}
	if code := b.pastedTokenLogin("any-token"); code != http.StatusServiceUnavailable {
		t.Errorf("%d, want 503", code)
	}
}

// ---- VNR-13: nothing is held across the read ---------------------------------------------------------------------

type gateKey struct{}

// gatedClusterStore blocks a Load made with a ctx carrying gateKey, AFTER taking its snapshot: the read returns what was
// stored before the block, the way a slow API server's answer is older than a write made meanwhile.
type gatedClusterStore struct {
	*memClusterStore
	entered chan struct{}
	release chan struct{}
}

func (g *gatedClusterStore) Load(ctx context.Context) ([]clusters.StoredCluster, error) {
	v, err := g.memClusterStore.Load(ctx)
	if ctx.Value(gateKey{}) != nil {
		g.entered <- struct{}{}
		<-g.release
	}
	return v, err
}

func TestASlowRegistryReadDoesNotBlockAHandlerAndANewerWriteIsNotRolledBack(t *testing.T) {
	ctx := context.Background()
	store := &gatedClusterStore{memClusterStore: &memClusterStore{}, entered: make(chan struct{}, 1), release: make(chan struct{})}
	b := replica(t, newFakeDocs(true), store)
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: b.api.srv.Certificate().Raw})
	_ = store.Save(ctx, []clusters.StoredCluster{{Name: "edge", Server: b.api.srv.URL, Token: "T", CAData: string(ca)}})
	b.h.ClusterAdmin().ReconcileClusters(ctx)
	if _, ok := b.h.Clusters.Get("edge"); !ok {
		t.Fatal("premise: edge is live")
	}

	done := make(chan struct{})
	go func() {
		b.h.ClusterAdmin().ReconcileClusters(context.WithValue(ctx, gateKey{}, true)) // reads the registry WITH edge, then waits
		close(done)
	}()
	<-store.entered
	// the handler removes the cluster while that read is still pending: it must not wait for it
	finished := make(chan int, 1)
	go func() { finished <- b.removeCluster("admin", "edge").Code }()
	select {
	case code := <-finished:
		if code != http.StatusOK {
			t.Fatalf("remove: %d", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("RemoveCluster waited for a slow registry read")
	}
	close(store.release)
	<-done
	if _, ok := b.h.Clusters.Get("edge"); ok {
		t.Fatal("a late, old read brought a removed cluster back")
	}
	b.h.ClusterAdmin().ReconcileClusters(ctx)
	if _, ok := b.h.Clusters.Get("edge"); ok {
		t.Fatal("the next read brought it back")
	}
}

// Audit VAI-07 (the strict profile): credentials replaced elsewhere that this replica cannot apply are not used for longer than
// CONFIG_MAX_STALENESS. Only that cluster is dropped here; the replica stays ready, healthy clusters are untouched, the sign-in goes on, and the
// cluster returns by itself when the saved details can be applied. Without a limit nothing is dropped (availability first).
func TestACredentialThatCannotBeReplacedIsNotUsedBeyondTheBoundAndOnlyThatClusterGoes(t *testing.T) {
	ctx := context.Background()
	store := &memClusterStore{}
	a, b := replica(t, newFakeDocs(true), store), replica(t, newFakeDocs(true), store)
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: a.api.srv.Certificate().Raw})
	edge := clusters.StoredCluster{Name: "edge", Server: a.api.srv.URL, Token: "OLD-TOKEN-VALUE", CAData: string(ca), Origin: clusters.OriginToken}
	other := clusters.StoredCluster{Name: "other", Server: a.api.srv.URL, Token: "OTHER-TOKEN", CAData: string(ca), Origin: clusters.OriginToken}
	if err := clusters.UpdateRegistry(ctx, store, func(l []clusters.StoredCluster) ([]clusters.StoredCluster, error) {
		return append(l, edge, other), nil
	}); err != nil {
		t.Fatal(err)
	}
	clock := withClock(b, 2*time.Minute)
	b.h.ReconcileConfig(ctx)
	if _, ok := b.h.Clusters.Get("edge"); !ok {
		t.Fatal("premise: b runs the cluster")
	}

	// the credentials are replaced elsewhere by details this replica cannot build
	if err := clusters.UpdateRegistry(ctx, store, func(l []clusters.StoredCluster) ([]clusters.StoredCluster, error) {
		for i := range l {
			if l[i].Name == "edge" {
				l[i].Token, l[i].Kubeconfig = "NEW-TOKEN-VALUE", "this is not a kubeconfig"
			}
		}
		return l, nil
	}); err != nil {
		t.Fatal(err)
	}
	b.h.ReconcileConfig(ctx)
	if e, ok := b.h.Clusters.Get("edge"); !ok || e.RESTConfig.BearerToken != "OLD-TOKEN-VALUE" {
		t.Fatal("within the bound the old entry keeps running")
	}
	// the replica itself stays fresh and ready: one cluster that cannot be rebuilt does not take it out
	clock.t = clock.t.Add(90 * time.Second)
	b.h.ReconcileConfig(ctx)
	if b.h.ConfigStale() {
		t.Fatal("a single cluster that cannot be rebuilt made the whole replica stale")
	}
	if _, ok := b.h.Clusters.Get("edge"); !ok {
		t.Fatal("dropped before the bound")
	}

	// past the bound: the old credentials are no longer used, and only that cluster is affected
	clock.t = clock.t.Add(40 * time.Second)
	b.h.ReconcileConfig(ctx)
	if _, ok := b.h.Clusters.Get("edge"); ok {
		t.Fatal("the replaced credential is still in use past the bound")
	}
	if _, ok := b.h.Clusters.Get("other"); !ok {
		t.Fatal("a healthy cluster was dropped")
	}
	if _, ok := b.h.Clusters.Get("home"); !ok {
		t.Fatal("the deployment's own cluster was dropped")
	}
	if b.h.ConfigStale() {
		t.Fatal("the replica went stale")
	}
	// it stays down while the saved details cannot be built, and is not rebuilt from the old ones
	clock.t = clock.t.Add(time.Hour)
	b.h.ReconcileConfig(ctx)
	if _, ok := b.h.Clusters.Get("edge"); ok {
		t.Fatal("the cluster came back on credentials that cannot be built")
	}

	// the details become buildable again (a corrected save): it returns by itself, on the new token
	if err := clusters.UpdateRegistry(ctx, store, func(l []clusters.StoredCluster) ([]clusters.StoredCluster, error) {
		for i := range l {
			if l[i].Name == "edge" {
				l[i].Token, l[i].Kubeconfig = "NEWER-TOKEN-VALUE", ""
			}
		}
		return l, nil
	}); err != nil {
		t.Fatal(err)
	}
	b.h.ReconcileConfig(ctx)
	if e, ok := b.h.Clusters.Get("edge"); !ok || e.RESTConfig.BearerToken != "NEWER-TOKEN-VALUE" {
		t.Fatal("the cluster did not return when its saved details could be applied")
	}
}

func TestWithoutALimitAClusterThatCannotBeRebuiltKeepsRunning(t *testing.T) {
	ctx := context.Background()
	store := &memClusterStore{}
	a, b := replica(t, newFakeDocs(true), store), replica(t, newFakeDocs(true), store)
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: a.api.srv.Certificate().Raw})
	edge := clusters.StoredCluster{Name: "edge", Server: a.api.srv.URL, Token: "OLD-TOKEN-VALUE", CAData: string(ca), Origin: clusters.OriginToken}
	_ = clusters.UpdateRegistry(ctx, store, func(l []clusters.StoredCluster) ([]clusters.StoredCluster, error) { return append(l, edge), nil })
	clock := withClock(b, 0)
	b.h.ReconcileConfig(ctx)
	_ = clusters.UpdateRegistry(ctx, store, func(l []clusters.StoredCluster) ([]clusters.StoredCluster, error) {
		l[0].Kubeconfig = "this is not a kubeconfig"
		return l, nil
	})
	b.h.ReconcileConfig(ctx)
	clock.t = clock.t.Add(24 * time.Hour)
	b.h.ReconcileConfig(ctx)
	if _, ok := b.h.Clusters.Get("edge"); !ok {
		t.Fatal("without CONFIG_MAX_STALENESS the cluster was dropped (the default is availability first)")
	}
}
