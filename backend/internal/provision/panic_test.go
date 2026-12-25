package provision

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/f1nn17/vinaire/backend/internal/safego"
)

// A panic in a provisioning run is the run's failure; one in what follows it does not end the process (audit 13, W-2).

func TestAPanicInARunIsItsErrorAndSaysNothing(t *testing.T) {
	ctx, log := context.Background(), func(string) {}
	node := Target{Host: "192.0.2.1"}
	// no Job: the first step dereferences it
	_, runErr := run(ctx, nil, NewRedactor(), Request{Provider: "k3s", Node: node, Token: "abcdef.0123456789abcdef", ServerURL: "https://x"}, Hooks{}, log)
	_, clusterErr := runCluster(ctx, nil, ClusterRequest{Provider: "k3s", Mode: ModeImport, Node: node}, ClusterHooks{}, log)
	resetErr := runReset(ctx, nil, ResetRequest{Provider: "k3s", Node: node}, log)
	for _, err := range []error{runErr, clusterErr, resetErr} {
		if !errors.Is(err, safego.ErrPanicked) {
			t.Error(err)
		}
	}
}

func TestAPanicInAHookAfterARunIsRecovered(t *testing.T) {
	recovered := make(chan string, 3)
	safego.SetObserver(func(where string) { recovered <- where })
	defer safego.SetObserver(nil)
	jobs := NewRegistry()
	job := func() *Job {
		j, err := jobs.New("alice", "none", "host")
		if err != nil {
			t.Fatal(err)
		}
		return j
	}
	wait := func() {
		select {
		case <-recovered:
		case <-time.After(10 * time.Second):
			t.Fatal("a hook's panic was not recovered")
		}
	}
	// an unknown provider ends each run at once; then the hook panics. One at a time: the registry limits running jobs
	Start(job(), Request{Provider: "none"}, Hooks{OnDone: func(string, error) { panic("x") }})
	wait()
	StartCluster(job(), ClusterRequest{Provider: "none"}, ClusterHooks{OnDone: func(string, error) { panic("x") }})
	wait()
	StartReset(job(), ResetRequest{Provider: "none"}, func(error) { panic("x") })
	wait()
}
