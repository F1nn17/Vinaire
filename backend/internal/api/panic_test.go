package api

// A panic outside the request's own goroutine must not end the process (audit 13, W-2): without the recovery these
// tests don't fail politely, the test binary dies.

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes"

	"github.com/f1nn17/vinaire/backend/internal/clusters"
	"github.com/f1nn17/vinaire/backend/internal/safego"
)

const panicSecret = "object-of-the-cluster-SECRET"

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// watchPanics returns the log and the places recovered so far.
func watchPanics(t *testing.T) (*lockedBuffer, func() []string) {
	t.Helper()
	log := &lockedBuffer{}
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(log, nil)))
	var mu sync.Mutex
	var places []string
	safego.SetObserver(func(where string) {
		mu.Lock()
		defer mu.Unlock()
		places = append(places, where)
	})
	t.Cleanup(func() {
		safego.SetObserver(nil)
		slog.SetDefault(old)
	})
	return log, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(places)
	}
}

type brokenNames struct{ clusters.NameCache }

func (b brokenNames) Keys(gvr schema.GroupVersionResource, match func(string) bool) ([]string, bool) {
	if gvr.Resource == "pods" {
		panic(panicSecret)
	}
	return b.NameCache.Keys(gvr, match)
}

func TestAPanicInOneKindsSearchLeavesItUnsearched(t *testing.T) {
	_, entry := newSearchAPI(t, "")
	p := newPodHarness(t, entry)
	startNameInformers(t, entry)
	log, places := watchPanics(t)
	var missed []string
	p.h.SearchUnsearched = func(kind string) { missed = append(missed, kind) }
	p.h.searchBudget = time.Minute
	healthy := entry.NameCache()
	entry.SetNameCache(brokenNames{healthy})

	code, body, skipped := p.searchFor("alice", "")
	kinds, _ := kindsOf(t, body)
	if code != http.StatusOK || skipped != "Pod" || slices.Contains(kinds, "Pod") || len(kinds) != len(searchKinds)-1 {
		t.Fatal(code, skipped, kinds)
	}
	if !slices.Equal(missed, []string{"Pod"}) || !slices.Equal(places(), []string{safego.Search}) {
		t.Error(missed, places())
	}
	if out := log.String(); strings.Contains(out, panicSecret) || !strings.Contains(out, "brokenNames.Keys") {
		t.Error("the log quotes the panic value or lacks the stack: " + out)
	}

	entry.SetNameCache(healthy)
	if code, body, skipped := p.searchFor("alice", ""); code != http.StatusOK || skipped != "" || !strings.Contains(body, `"Pod"`) {
		t.Fatal(code, skipped, body)
	}
}

// joinThenPanic is a clock that holds the shared question until released, then panics in it.
func joinThenPanic(release <-chan struct{}) func() time.Time {
	return func() time.Time { <-release; panic(panicSecret) }
}

// twice asks the same question from two goroutines, the second joining the first, and returns both errors.
func twice(t *testing.T, release chan struct{}, ask func() error) []error {
	t.Helper()
	errs := make(chan error, 2)
	for range 2 {
		go func() { errs <- ask() }()
	}
	settle() // both are waiting for the one question
	close(release)
	var out []error
	for range 2 {
		select {
		case err := <-errs:
			out = append(out, err)
		case <-time.After(10 * time.Second):
			t.Fatal("a waiter of the shared question hangs after its panic")
		}
	}
	return out
}

func TestAPanicInASharedSearchListReachesEveryWaiterAndIsNotKept(t *testing.T) {
	_, entry := newSearchAPI(t, "")
	_, places := watchPanics(t)
	release := make(chan struct{})
	c := &searchCache{now: joinThenPanic(release)}
	ask := func() error {
		_, err := c.names(context.Background(), "alice", entry, entry.RESTConfigForToken("alice"), podsResource)
		return err
	}
	for _, err := range twice(t, release, ask) {
		if !errors.Is(err, safego.ErrPanicked) {
			t.Error(err)
		}
	}
	if !slices.Equal(places(), []string{safego.SearchList}) || len(c.entries) != 0 || len(c.slots) != 0 {
		t.Fatal(places(), len(c.entries), len(c.slots))
	}
	c.now = nil
	if err := ask(); err != nil {
		t.Fatal("the next question is poisoned: ", err)
	}
}

func TestAPanicInASharedAccessReviewReachesEveryWaiterAndIsNotKept(t *testing.T) {
	_, entry := newSearchAPI(t, "")
	_, places := watchPanics(t)
	cfg := entry.RESTConfigForToken("alice")
	cs, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{})
	a := &listAccess{now: joinThenPanic(release)}
	ask := func() error {
		_, err := a.mayList(context.Background(), entry, cfg, cs, podsResource, "")
		return err
	}
	for _, err := range twice(t, release, ask) {
		if !errors.Is(err, safego.ErrPanicked) {
			t.Error(err)
		}
	}
	if !slices.Equal(places(), []string{safego.AccessReview}) || len(a.answers) != 0 {
		t.Fatal(places(), a.answers)
	}
	a.now = nil
	if err := ask(); err != nil {
		t.Fatal("the next question is poisoned: ", err)
	}
}

func TestAPanicWhileAskingForAClustersStatusLeavesItUnreachable(t *testing.T) {
	_, places := watchPanics(t)
	// an entry without a REST config: clusterStatus dereferences it
	p := newPodHarness(t, &clusters.Entry{Name: "panics-in-status"})
	w := httptest.NewRecorder()
	p.h.ClusterAdmin().ListClusters(w, httptest.NewRequest(http.MethodGet, "/api/v1/clusters", nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"unreachable"`) {
		t.Fatal(w.Code, w.Body.String())
	}
	if !slices.Equal(places(), []string{safego.ClusterStatus}) {
		t.Error(places())
	}
}

func TestAPanicInAMetricsQueryIsItsError(t *testing.T) {
	_, places := watchPanics(t)
	fetch := func(context.Context, string, url.Values) ([]byte, error) { panic(panicSecret) }
	_, errs := runRangeQueries(t.Context(), fetch, []metricQuery{{}, {}}, time.Unix(0, 0), time.Unix(60, 0), 15)
	if !errors.Is(errs[0], safego.ErrPanicked) || !errors.Is(errs[1], safego.ErrPanicked) || len(places()) != 2 {
		t.Fatal(errs, places())
	}
}

type brokenStore struct{ clusters.Store }

func (brokenStore) Load(context.Context) ([]clusters.StoredCluster, error) { panic(panicSecret) }

func TestAPanicInAConfigSyncPassDoesNotEndTheLoop(t *testing.T) {
	_, places := watchPanics(t)
	p := newPodHarness(t)
	p.h.ClusterStore = brokenStore{}
	p.h.reconcileTick(t.Context())
	p.h.reconcileTick(t.Context())
	if !slices.Equal(places(), []string{safego.ConfigSync, safego.ConfigSync}) {
		t.Error(places())
	}
}
