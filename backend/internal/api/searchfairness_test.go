package api

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/rest"

	"github.com/f1nn17/vinaire/backend/internal/authn"
	"github.com/f1nn17/vinaire/backend/internal/clusters"
)

func testSession(id, token, cluster string) *authn.Session {
	return &authn.Session{ID: id, K8sToken: token, Cluster: cluster, ExpiresAt: time.Now().Add(time.Hour)}
}

// Two people: one asks for far more lists than there are slots, and the other is still served at once.
func TestOnePersonCannotTakeEverySearchSlot(t *testing.T) {
	var mu sync.Mutex
	inFlight, most := 0, 0
	release := make(chan struct{})
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.Header.Get("Authorization"), "alice") {
			mu.Lock()
			inFlight++
			most = max(most, inFlight)
			mu.Unlock()
			<-release
			mu.Lock()
			inFlight--
			mu.Unlock()
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"kind":"PartialObjectMetadataList","apiVersion":"meta.k8s.io/v1","items":[]}`)
	}))
	defer srv.Close()
	entry, err := clusters.EntryFromRESTConfig("home", &rest.Config{Host: srv.URL, BearerToken: "vinaires-own", TLSClientConfig: rest.TLSClientConfig{Insecure: true}}, "")
	if err != nil {
		t.Fatal(err)
	}

	waited := map[string]int{}
	c := &searchCache{waited: func(limit string, _ time.Duration) { mu.Lock(); defer mu.Unlock(); waited[limit]++ }}
	ask := func(ctx context.Context, who string, i int) error {
		gvr := schema.GroupVersionResource{Version: "v1", Resource: fmt.Sprintf("kind%d", i)}
		_, err := c.names(ctx, who, entry, entry.RESTConfigForToken(who), gvr)
		return err
	}
	var wg sync.WaitGroup
	for i := range 3 * searchFillConcurrency {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := ask(t.Context(), "alice", i); err != nil {
				t.Error(err)
			}
		}()
	}
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		mu.Lock()
		n := inFlight
		mu.Unlock()
		if n == searchFillPerPerson {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d of alice's lists in flight", n)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	for i := range 6 {
		if err := ask(ctx, "bob", i); err != nil {
			t.Fatalf("bob waits behind alice: %v", err)
		}
	}
	close(release)
	wg.Wait()
	if most != searchFillPerPerson {
		t.Errorf("alice had %d lists in flight, the limit is %d", most, searchFillPerPerson)
	}
	mu.Lock()
	defer mu.Unlock()
	if waited["person"] == 0 || waited["total"] == 0 {
		t.Errorf("waits observed: %v", waited)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.people) != 0 {
		t.Errorf("%d people still counted", len(c.people))
	}
}

// An expired read limit is the cluster not answering, not a bad gateway with Go's words.
func TestAnExpiredReadLimitIs504(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewTLSServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	defer close(release)
	entry, err := clusters.EntryFromRESTConfig("home", &rest.Config{Host: srv.URL, BearerToken: "vinaires-own", TLSClientConfig: rest.TLSClientConfig{Insecure: true}}, "")
	if err != nil {
		t.Fatal(err)
	}
	p := newPodHarness(t, entry)
	limited := ReadDeadline(100 * time.Millisecond)(http.HandlerFunc(p.h.Pods))
	code, body := p.get(limited.ServeHTTP, "alice", "/api/v1/pods", "")
	if code != http.StatusGatewayTimeout || !strings.Contains(body, clusterDidNotAnswer) || strings.Contains(body, "deadline") {
		t.Fatalf("%d %s", code, body)
	}
}
