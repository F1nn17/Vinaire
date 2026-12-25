package helm

import (
	"context"
	"errors"
	"testing"
	"time"

	"k8s.io/client-go/rest"

	"github.com/f1nn17/vinaire/backend/internal/safego"
)

// A panic in a background load or install must not end the process or leave anyone waiting (audit 13, W-2).

func TestAPanicLoadingAnIndexReachesTheWaiter(t *testing.T) {
	c := newCatalog(Config{Repos: []Repo{{Name: "broken", URL: "https://charts.example"}}}, nil) // no HTTP client
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	for range 2 {
		if _, err := c.index(ctx, c.cfg.Repos[0]); !errors.Is(err, safego.ErrPanicked) {
			t.Fatal(err)
		}
	}
	res := c.Search(ctx, "", "", "")
	if res.Errors["broken"] != safego.ErrPanicked.Error() {
		t.Fatalf("%+v", res)
	}
}

func TestAPanicInAnInstallFailsTheJob(t *testing.T) {
	js := NewJobs()
	finished := make(chan error, 1)
	// no Releases: the run dereferences it
	j, err := js.StartInstall(nil, &rest.Config{}, "alice", InstallRequest{Release: "r", Namespace: "default"},
		func(_ *InstallResult, err error) { finished <- err })
	if err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-finished:
		if !errors.Is(err, safego.ErrPanicked) || !j.Finished() {
			t.Fatal(err, j.Finished())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the job never ends")
	}
}
