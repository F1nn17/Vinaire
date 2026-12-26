package provision

import (
	"testing"
	"time"
)

func TestASubscriberGetsWhatItHasNotSeenAndThenTheRest(t *testing.T) {
	j := newJob(t)
	j.Log("zero")
	j.Step("one")
	replay, live, cancel := j.Subscribe(0)
	defer cancel()
	if len(replay) != 1 || replay[0].Seq != 1 || replay[0].Text != "one" || replay[0].Kind != EventStep {
		t.Fatalf("replay: %+v", replay)
	}
	select {
	case ev, ok := <-live:
		t.Fatalf("a running job's channel gave %+v %v", ev, ok)
	default:
	}
	j.Log("two")
	if ev := <-live; ev.Text != "two" || ev.Kind != EventLog {
		t.Errorf("live: %+v", ev)
	}
	j.finish(StatusFailed, "it broke", "")
	if ev := <-live; ev.Kind != EventStatus || ev.Status != StatusFailed || ev.Text != "it broke" {
		t.Errorf("last: %+v", ev)
	}
	if _, ok := <-live; ok {
		t.Error("still open after the end")
	}
	// after the end there is only the replay
	replay, live, stop := j.Subscribe(-1)
	stop()
	if _, ok := <-live; ok || len(replay) != 4 {
		t.Errorf("after the end: %d events, open %v", len(replay), ok)
	}
}

func TestASuccessSaysFinished(t *testing.T) {
	j := newJob(t)
	j.finish(StatusSucceeded, "", "n1")
	s := j.Snapshot()
	if len(s.Events) != 1 || s.Events[0].Text != "finished" || s.NodeName != "n1" || s.Error != "" {
		t.Errorf("%+v", s)
	}
}

func TestAFinishedRunIsForgottenAfterAWhile(t *testing.T) {
	r := NewRegistry()
	old, err := r.New("alice", "k3s", "h")
	if err != nil {
		t.Fatal(err)
	}
	old.finish(StatusSucceeded, "", "")
	old.mu.Lock()
	old.finished = time.Now().Add(-finishedTTL - time.Minute)
	old.mu.Unlock()
	if _, err := r.New("alice", "k3s", "h"); err != nil {
		t.Fatal(err)
	}
	if _, ok := r.Get(old.ID, "alice"); ok {
		t.Error("still there")
	}
}
