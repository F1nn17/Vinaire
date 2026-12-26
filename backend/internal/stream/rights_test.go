package stream

// Roadmap Phase 171: a stream re-asks the cluster about the right it was opened with. A "no" closes it at once, a
// question that can't be answered closes it after three in a row, and nothing but the caller's own credential asks.

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/gorilla/websocket"
	authzv1 "k8s.io/api/authorization/v1"
	"k8s.io/client-go/rest"

	"github.com/f1nn17/vinaire/backend/internal/authn"
	"github.com/f1nn17/vinaire/backend/internal/clusters"
	"github.com/f1nn17/vinaire/backend/internal/originrule"
)

// script answers one round after another; the last answer repeats.
func script(answers ...error) (rightsAsker, *atomic.Int32) {
	var n atomic.Int32
	return func(context.Context) (bool, error) {
		i := int(n.Add(1)) - 1
		if i >= len(answers) {
			i = len(answers) - 1
		}
		switch a := answers[i]; {
		case a == nil:
			return true, nil
		case errors.Is(a, errNo):
			return false, nil
		default:
			return false, a
		}
	}, &n
}

var (
	errNo   = errors.New("no")
	errDown = errors.New("cluster unreachable")
)

func watched(t *testing.T, ask rightsAsker) (context.Context, *guard) {
	t.Helper()
	ctx, g := newGuardReason(context.Background(), nil, 0, 0)
	t.Cleanup(g.cancel)
	g.watchRights(ctx, ask)
	return ctx, g
}

func TestANoClosesAStreamAtOnce(t *testing.T) {
	shortChecks(t)
	ask, asked := script(nil, errNo, nil)
	ctx, g := watched(t, ask)
	waitDone(t, ctx, "rights revoked")
	if g.Reason() != ReasonRightsRevoked || asked.Load() != 2 {
		t.Fatalf("reason %q after %d checks", g.Reason(), asked.Load())
	}
}

func TestThreeFailedChecksInARowCloseAStreamAndAnAnswerStartsAgain(t *testing.T) {
	shortChecks(t)
	// two failures, an answer, two failures, an answer: never three in a row
	ask, asked := script(errDown, errDown, nil, errDown, errDown, nil)
	ctx, _ := watched(t, ask)
	for end := time.Now().Add(3 * time.Second); asked.Load() < 10; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the checks stopped")
		}
	}
	if ctx.Err() != nil {
		t.Fatal("closed although no three checks in a row failed")
	}

	ask, asked = script(nil, errDown)
	ctx, g := watched(t, ask)
	waitDone(t, ctx, "unverifiable")
	if g.Reason() != ReasonRightsUnverifiable || asked.Load() != 4 {
		t.Fatalf("reason %q after %d checks, want %q after one answer and three failures", g.Reason(), asked.Load(), ReasonRightsUnverifiable)
	}
}

func TestAPanicInTheRightsCheckEndsTheStream(t *testing.T) {
	shortChecks(t)
	ctx, g := watched(t, func(context.Context) (bool, error) { panic("x") })
	waitDone(t, ctx, "panic")
	if g.Reason() != ReasonRightsUnverifiable {
		t.Fatalf("reason %q", g.Reason())
	}
}

func TestALeftStreamGetsNoReasonFromACancelledCheck(t *testing.T) {
	shortChecks(t)
	asking := make(chan struct{}, 1)
	ctx, g := newGuardReason(context.Background(), nil, 0, 0)
	g.watchRights(ctx, func(ctx context.Context) (bool, error) {
		asking <- struct{}{}
		<-ctx.Done()
		return false, nil
	})
	<-asking
	g.cancel() // the client left while the cluster was being asked
	time.Sleep(50 * time.Millisecond)
	if r := g.Reason(); r != "" {
		t.Fatalf("reason %q for a stream the client left", r)
	}
}

// rightsCluster is an API server that keeps a log open and answers access reviews as answer says.
type rightsCluster struct {
	mu     sync.Mutex
	answer string // "yes", "no", "error", "hang", "unevaluated"
	asked  []string
	done   chan struct{}
}

func (c *rightsCluster) set(a string) { c.mu.Lock(); c.answer = a; c.mu.Unlock() }

func (c *rightsCluster) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if strings.HasSuffix(r.URL.Path, "/log") || strings.HasSuffix(r.URL.Path, "/exec") {
		if strings.HasSuffix(r.URL.Path, "/log") {
			_, _ = io.WriteString(w, "a line\n")
			w.(http.Flusher).Flush()
		}
		select {
		case <-r.Context().Done():
		case <-c.done:
		}
		return
	}
	if !strings.HasSuffix(r.URL.Path, "/selfsubjectaccessreviews") {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	body, _ := io.ReadAll(r.Body)
	var review authzv1.SelfSubjectAccessReview
	// client-go sends protobuf to an API server unless told otherwise; the fixture asks for JSON
	_ = json.Unmarshal(body, &review)
	ra := review.Spec.ResourceAttributes
	c.mu.Lock()
	answer := c.answer
	if ra != nil {
		c.asked = append(c.asked, strings.Join([]string{ra.Verb, ra.Resource, ra.Subresource, ra.Namespace, ra.Name, r.Header.Get("Authorization")}, " "))
	}
	c.mu.Unlock()
	status := map[string]any{"allowed": answer == "yes"}
	switch answer {
	case "error":
		w.WriteHeader(http.StatusInternalServerError)
		return
	case "hang":
		select {
		case <-r.Context().Done():
		case <-c.done:
		}
		return
	case "unevaluated":
		status["evaluationError"] = "the webhook did not answer"
	case "denied":
		status["denied"], status["evaluationError"] = true, "a role is missing"
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"kind": "SelfSubjectAccessReview", "apiVersion": "authorization.k8s.io/v1", "status": status})
}

// fixture is a cluster that answers "yes" until told otherwise, its registry entry and a signed-in person.
func rightsFixture(t *testing.T, mode string) (*rightsCluster, *clusters.Registry, *clusters.Entry, *authn.Manager, *authn.Session) {
	t.Helper()
	api := &rightsCluster{answer: "yes", done: make(chan struct{})}
	srv := httptest.NewTLSServer(api)
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(api.done) })
	cfg := &rest.Config{Host: srv.URL, BearerToken: "backend", TLSClientConfig: rest.TLSClientConfig{Insecure: true}}
	cfg.ContentType = "application/json"
	entry, err := clusters.EntryFromRESTConfig("home", cfg, "")
	if err != nil {
		t.Fatal(err)
	}
	reg := clusters.NewRegistry()
	reg.Add(entry)
	mgr, err := authn.NewManager(context.Background(), authn.ManagerConfig{AuthMode: mode})
	if err != nil {
		t.Fatal(err)
	}
	sess := &authn.Session{ID: "mine", K8sToken: "person", Username: "alice", ExpiresAt: time.Now().Add(time.Hour)}
	if err := mgr.Sessions.Create(sess); err != nil {
		t.Fatal(err)
	}
	return api, reg, entry, mgr, sess
}

func (c *rightsCluster) questions() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.asked...)
}

func TestTheRightsAreAskedWithTheSessionsCurrentToken(t *testing.T) {
	api, _, entry, mgr, sess := rightsFixture(t, "token")
	ask := askRights(mgr, sess, entry, []authzv1.ResourceAttributes{podRight("create", "exec", "ns", "web")})
	round := func() {
		if allowed, err := ask(context.Background()); !allowed || err != nil {
			t.Fatalf("%v %v", allowed, err)
		}
	}
	round()
	renewed := *sess
	renewed.K8sToken = "renewed"
	if err := mgr.Sessions.Update(&renewed); err != nil {
		t.Fatal(err)
	}
	round()
	want := []string{"create pods exec ns web Bearer person", "create pods exec ns web Bearer renewed"}
	if got := api.questions(); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("asked %v", got)
	}
	mgr.Sessions.Delete(sess.ID)
	if _, err := ask(context.Background()); !errors.Is(err, errSessionGone) || len(api.questions()) != 2 {
		t.Errorf("after the session ended: %v, %v", err, api.questions())
	}
}

// Without sign-in the operations run as Vinaire, so it is Vinaire's right that is asked.
func TestWithoutSignInTheRightsAreAskedAsTheOperationRuns(t *testing.T) {
	api, _, entry, mgr, sess := rightsFixture(t, "disabled")
	ask := askRights(mgr, sess, entry, []authzv1.ResourceAttributes{podRight("get", "log", "ns", "web")})
	if allowed, err := ask(context.Background()); !allowed || err != nil {
		t.Fatalf("%v %v", allowed, err)
	}
	if got := api.questions(); len(got) != 1 || got[0] != "get pods log ns web Bearer backend" {
		t.Errorf("asked %v", got)
	}
}

func TestATerminalEndsWhenTheRightToExecIsTakenAway(t *testing.T) {
	shortChecks(t)
	api, reg, _, mgr, _ := rightsFixture(t, "token")
	audited := make(chan string, 4)
	r := chi.NewRouter()
	r.Get("/exec/{namespace}/{name}", ServeExec(reg, mgr, originrule.Rule{}, func(action, _, _ string, detail map[string]any) {
		by, _ := detail["closed_by"].(string)
		audited <- action + " " + by
	}))
	ui := httptest.NewServer(r)
	t.Cleanup(ui.Close)
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(ui.URL, "http")+"/exec/ns/web?container=c",
		http.Header{"Cookie": {"vinaire_session=mine"}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	time.Sleep(60 * time.Millisecond)
	api.set("no")
	_, msg, err := conn.ReadMessage()
	if err != nil || !strings.Contains(string(msg), "[session closed: rights-revoked]") {
		t.Fatalf("%q %v", msg, err)
	}
	for _, want := range []string{"exec ", "exec-ended rights-revoked"} {
		if got := <-audited; got != want {
			t.Errorf("record %q, want %q", got, want)
		}
	}
	if got := api.questions(); len(got) == 0 || got[0] != "create pods exec ns web Bearer person" {
		t.Errorf("asked %v", got)
	}
}

func TestANodeTerminalEndsWhenTheRightToCreateNodesIsTakenAway(t *testing.T) {
	shortChecks(t)
	api, _, entry, _, _ := rightsFixture(t, "token")
	counts := &gateCounts{}
	conn, _, _ := serveTerminal(t, testGate{hang: true, entry: entry, counts: counts})
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	time.Sleep(60 * time.Millisecond)
	api.set("no")
	_, msg, err := conn.ReadMessage()
	if err != nil || !strings.Contains(string(msg), "[session closed: rights-revoked]") {
		t.Fatalf("%q %v", msg, err)
	}
	waitNoTerminals(t)
	if _, closed := counts.get(); len(closed) != 1 || closed[0] != ReasonRightsRevoked {
		t.Errorf("counted %v", closed)
	}
	got := api.questions()
	if len(got) < 2 || got[0] != "create nodes    Bearer t" || got[1] != "list nodes    Bearer t" {
		t.Errorf("asked %q", got)
	}
}

func TestALogStreamEndsWhenTheRightIsTakenAwayOrCannotBeChecked(t *testing.T) {
	shortChecks(t)
	old := rightsCheckTimeoutNs.Swap(int64(50 * time.Millisecond))
	t.Cleanup(func() { rightsCheckTimeoutNs.Store(old) })
	for answer, reason := range map[string]string{
		"no": ReasonRightsRevoked, "denied": ReasonRightsRevoked, "error": ReasonRightsUnverifiable, "hang": ReasonRightsUnverifiable,
		"unevaluated": ReasonRightsUnverifiable,
	} {
		t.Run(answer, func(t *testing.T) {
			api, reg, _, mgr, _ := rightsFixture(t, "token")
			audited := make(chan string, 4)
			r := chi.NewRouter()
			r.Get("/logs/{namespace}/{name}", ServeLogs(reg, mgr, originrule.Rule{}, func(action, name, identity string, detail map[string]any) {
				by, _ := detail["closed_by"].(string)
				audited <- action + " " + name + " " + identity + " " + by
			}))
			ui := httptest.NewServer(r)
			t.Cleanup(ui.Close)
			conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(ui.URL, "http")+"/logs/ns/web?container=c",
				http.Header{"Cookie": {"vinaire_session=mine"}})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = conn.Close() }()
			_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
			var line logLine
			if err := conn.ReadJSON(&line); err != nil || line.Text != "a line" {
				t.Fatalf("first line: %+v %v", line, err)
			}
			time.Sleep(80 * time.Millisecond) // several checks answered "yes"
			select {
			case a := <-audited:
				t.Fatalf("closed while the right was there: %s", a)
			default:
			}
			api.set(answer)
			if err := conn.ReadJSON(&line); err != nil || line.Text != "[session closed: "+reason+"]" {
				t.Fatalf("last line: %+v %v", line, err)
			}
			if got := <-audited; got != "logs-ended web alice "+reason {
				t.Errorf("record: %q", got)
			}
			api.mu.Lock()
			defer api.mu.Unlock()
			if len(api.asked) == 0 || api.asked[0] != "get pods log ns web Bearer person" {
				t.Errorf("asked: %v", api.asked)
			}
		})
	}
}
