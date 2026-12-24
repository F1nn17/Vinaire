package api

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"k8s.io/client-go/rest"

	"github.com/f1nn17/vinaire/backend/internal/authn"
	"github.com/f1nn17/vinaire/backend/internal/clusters"
)

// rbacFake is an API server that knows who may list what: token -> resource -> namespaces ("*" = all).
type rbacFake struct {
	mu    sync.Mutex
	may   map[string]map[string]bool
	lists map[string]int // "token resource" -> how often listed
}

func (f *rbacFake) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	resource := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
	f.lists[token+" "+resource]++
	w.Header().Set("Content-Type", "application/json")
	if !f.may[token][resource] {
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"Forbidden","code":403}`)
		return
	}
	// every identity's cluster-wide list returns objects only it may know of
	_ = json.NewEncoder(w).Encode(map[string]any{
		"kind": "PartialObjectMetadataList", "apiVersion": "meta.k8s.io/v1",
		"items": []any{map[string]any{"kind": "PartialObjectMetadata", "apiVersion": "meta.k8s.io/v1",
			"metadata": map[string]any{"name": "x-" + resource + "-of-" + token, "namespace": "ns-" + token}}},
	})
}

func searchHarness(t *testing.T) (*rbacFake, *Handler, *authn.Manager, func(token string) []string) {
	t.Helper()
	f := &rbacFake{may: map[string]map[string]bool{}, lists: map[string]int{}}
	srv := httptest.NewTLSServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	entry, err := clusters.EntryFromRESTConfig("home", &rest.Config{Host: srv.URL, BearerToken: "vinaires-own", TLSClientConfig: rest.TLSClientConfig{Insecure: true}}, "")
	if err != nil {
		t.Fatal(err)
	}
	reg := clusters.NewRegistry()
	reg.Add(entry)
	mgr, err := authn.NewManager(t.Context(), authn.ManagerConfig{AuthMode: "token", CookieSameSite: "strict"})
	if err != nil {
		t.Fatal(err)
	}
	// Vinaire's own identity may read everything: nothing of it may ever show
	f.may["vinaires-own"] = map[string]bool{"pods": true, "secrets": true, "configmaps": true}
	f.may["alice"] = map[string]bool{"pods": true, "secrets": true}
	f.may["bob"] = map[string]bool{"configmaps": true}
	for _, tok := range []string{"alice", "bob"} {
		_ = mgr.Sessions.Create(&authn.Session{ID: "s-" + tok, K8sToken: tok, ExpiresAt: time.Now().Add(time.Hour)})
	}
	h := NewHandler(reg, mgr, ObservabilityConfig{})
	search := func(token string) []string {
		r := httptest.NewRequest(http.MethodGet, "/api/v1/search?q=x-", nil)
		r.AddCookie(&http.Cookie{Name: "vinaire_session", Value: "s-" + token})
		w := httptest.NewRecorder()
		mgr.Middleware(http.HandlerFunc(h.Search)).ServeHTTP(w, r)
		var got []SearchResult
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
		var names []string
		for _, g := range got {
			names = append(names, g.Name)
		}
		return names
	}
	return f, h, mgr, search
}

// Nobody is ever answered from another person's cache, warm or cold, and never from Vinaire's own view.
func TestSearchShowsOnlyWhatTheCallerMayList(t *testing.T) {
	f, _, _, search := searchHarness(t)
	alice, bob := "x-pods-of-alice x-secrets-of-alice", "x-configmaps-of-bob"
	for round := range 3 {
		if got := strings.Join(search("alice"), " "); got != alice {
			t.Fatalf("round %d: alice sees %q, want %q", round, got, alice)
		}
		if got := strings.Join(search("bob"), " "); got != bob {
			t.Fatalf("round %d: bob sees %q, want %q", round, got, bob)
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for key := range f.lists {
		if strings.HasPrefix(key, "vinaires-own ") {
			t.Errorf("listed with Vinaire's own identity: %s", key)
		}
	}
	if n := f.lists["alice pods"]; n != 1 {
		t.Errorf("alice's pods were listed %d times in three searches: the answer isn't kept", n)
	}
	if n := f.lists["bob pods"]; n != 3 {
		t.Errorf("bob's refused list was asked %d times, want 3: an error must not be kept", n)
	}
}

func TestSearchForgetsARevokedRightAfterTheTTL(t *testing.T) {
	f, h, _, search := searchHarness(t)
	now := time.Now()
	var mu sync.Mutex
	h.search.now = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	advance := func(d time.Duration) { mu.Lock(); defer mu.Unlock(); now = now.Add(d) }

	search("alice")
	f.mu.Lock()
	delete(f.may["alice"], "secrets")
	f.mu.Unlock()
	advance(searchCacheTTL - time.Second)
	if got := search("alice"); len(got) != 2 {
		t.Fatalf("within the TTL: %v", got)
	}
	advance(2 * time.Second)
	if got := strings.Join(search("alice"), " "); got != "x-pods-of-alice" {
		t.Fatalf("after the TTL a revoked right still shows: %q", got)
	}
}

func TestSearchCacheStaysBounded(t *testing.T) {
	c := &searchCache{}
	names := make([]objectName, searchCacheMaxNames/3)
	for i := range 10 {
		c.put(strings.Repeat("k", i+1), searchEntry{names: names, expires: time.Now().Add(time.Minute)})
	}
	if c.size > searchCacheMaxNames || len(c.entries) > 2 {
		t.Fatalf("size %d, %d entries", c.size, len(c.entries))
	}
}
