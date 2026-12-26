package stream

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/gorilla/websocket"

	"github.com/f1nn17/vinaire/backend/internal/authn"
	"github.com/f1nn17/vinaire/backend/internal/originrule"
	"github.com/f1nn17/vinaire/backend/internal/provision"
)

// watchRun serves the progress stream of a run that goes on, and opens it as the person who started it.
func watchRun(t *testing.T, lifetime time.Duration) (*websocket.Conn, *authn.Manager, *provision.Job, *auditRecords) {
	t.Helper()
	mgr, err := authn.NewManager(context.Background(), authn.ManagerConfig{AuthMode: "token"})
	if err != nil {
		t.Fatal(err)
	}
	sess := &authn.Session{ID: "s-watch", K8sToken: "t", ExpiresAt: time.Now().Add(lifetime)}
	_ = mgr.Sessions.Create(sess)
	reg := provision.NewRegistry()
	job, err := reg.New(sess.OwnerKey(), "k3s", "192.0.2.10")
	if err != nil {
		t.Fatal(err)
	}
	job.Step("Starting")
	records := &auditRecords{list: map[string]map[string]any{}}
	router := chi.NewRouter()
	router.Get("/{id}", ServeProvision(reg, mgr, originrule.Rule{}, func(action, name, _ string, detail map[string]any) {
		records.mu.Lock()
		defer records.mu.Unlock()
		detail["name"] = name
		records.list[action] = detail
	}))
	srv := httptest.NewServer(router)
	t.Cleanup(srv.Close)
	h := http.Header{}
	h.Add("Cookie", "vinaire_session=s-watch")
	c, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http")+"/"+job.ID, h)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c, mgr, job, records
}

// readEvents reads until the server closes the socket.
func runEvents(t *testing.T, c *websocket.Conn) []provision.Event {
	t.Helper()
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	var got []provision.Event
	for {
		var ev provision.Event
		if err := c.ReadJSON(&ev); err != nil {
			var timeout net.Error
			if errors.As(err, &timeout) && timeout.Timeout() {
				t.Fatal("the run is still being watched")
			}
			return got
		}
		got = append(got, ev)
	}
}

// A sign-out, an administrator's revoke and the session's expiry end the watching, not the run.
func TestAWatcherOfAProvisioningRunIsCutOffWithItsSession(t *testing.T) {
	for name, tc := range map[string]struct {
		lifetime time.Duration
		end      func(*authn.Manager)
	}{
		"revoked": {time.Hour, func(m *authn.Manager) { m.Sessions.Delete("s-watch") }},
		"expired": {time.Second, func(*authn.Manager) {}},
	} {
		t.Run(name, func(t *testing.T) {
			shortChecks(t)
			c, mgr, job, records := watchRun(t, tc.lifetime)
			var first provision.Event
			if err := c.ReadJSON(&first); err != nil || first.Text != "Starting" {
				t.Fatalf("%+v %v", first, err)
			}
			tc.end(mgr)
			got := runEvents(t, c)
			if len(got) != 1 || got[0].Seq != -1 || got[0].Text != "[session closed: "+ReasonSessionEnded+"]" {
				t.Fatalf("the person was not told why: %+v", got)
			}
			d := records.wait(t, "provision-watch-ended")
			if d["closed_by"] != ReasonSessionEnded || d["job"] != job.ID || d["name"] != "192.0.2.10" || d["subject"] == "" {
				t.Fatalf("audit %v", d)
			}
			job.Step("after")
			if s := job.Snapshot(); s.Status != provision.StatusRunning || s.Events[len(s.Events)-1].Text != "after" {
				t.Fatalf("the run was touched: %+v", s)
			}
		})
	}
}

func TestAWatcherWithALiveSessionKeepsWatching(t *testing.T) {
	shortChecks(t)
	c, _, job, records := watchRun(t, time.Hour)
	var ev provision.Event
	if err := c.ReadJSON(&ev); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond) // several checks
	job.Log("later")
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	if err := c.ReadJSON(&ev); err != nil || ev.Text != "later" {
		t.Fatalf("%+v %v", ev, err)
	}
	if _, ok := records.detail("provision-watch-ended"); ok {
		t.Fatal("a watch that goes on is on record as ended")
	}
}
