package provision

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// What a whole run does — succeed, fail at each step, redact — with machines that are scripts (Request.Dial).

const (
	nodePassword = "node-password-123"
	cpPassword   = "cp-password-456"
	k3sToken     = "K10abcdef0123456789::server:token-value"
)

// machine answers a run's scripts. failOn names a piece of the script that makes it fail.
type machine struct {
	mu      sync.Mutex
	failOn  string
	lines   []string
	capture string
	scripts []string
	closed  int
}

func (m *machine) see(script string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.scripts = append(m.scripts, script)
	if m.failOn != "" && strings.Contains(script, m.failOn) {
		return errors.New("boom near " + nodePassword)
	}
	return nil
}

func (m *machine) Run(_ context.Context, script string, onLine func(string)) error {
	for _, l := range m.lines {
		onLine(l)
	}
	return m.see(script)
}

func (m *machine) Capture(_ context.Context, script string) (string, error) {
	return m.capture, m.see(script)
}

func (m *machine) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.closed++
	return nil
}

// fleet dials machines by host:port and remembers which were dialed.
type fleet struct {
	machines map[string]*machine
	mu       sync.Mutex
	dialed   []string
}

func (f *fleet) dial(_ context.Context, address string, creds Credentials, _ string) (Runner, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.dialed = append(f.dialed, address)
	if m, ok := f.machines[address]; ok {
		return m, nil
	}
	return nil, errors.New("no route with " + creds.Password.Reveal())
}

const (
	nodeAddr = "192.0.2.10:22"
	cpAddr   = "192.0.2.20:22"
)

func target(host, password string) Target {
	return Target{Host: host, Port: 22, Creds: Credentials{Username: "root", Password: Secret(password)}}
}

func joinRequest(f *fleet) Request {
	return Request{
		Provider: "k3s", Node: target("192.0.2.10", nodePassword), ServerURL: "https://192.0.2.20:6443",
		Token: k3sToken, Dial: f.dial,
	}
}

func worker() *machine {
	return &machine{lines: []string{"FACT:hostname=Worker-1"}}
}

type outcome struct {
	name string
	err  error
	snap Snapshot
}

func (o outcome) text() string {
	var b strings.Builder
	for _, e := range o.snap.Events {
		b.WriteString(e.Text + "\n")
	}
	return b.String()
}

func newJob(t *testing.T) *Job {
	t.Helper()
	j, err := NewRegistry().New("alice", "k3s", "h")
	if err != nil {
		t.Fatal(err)
	}
	return j
}

func await(t *testing.T, job *Job, done <-chan outcome) outcome {
	t.Helper()
	select {
	case o := <-done:
		o.snap = job.Snapshot()
		return o
	case <-time.After(10 * time.Second):
		t.Fatal("the run did not end")
		return outcome{}
	}
}

func startJoin(t *testing.T, req Request, hooks Hooks) outcome {
	t.Helper()
	job, done := newJob(t), make(chan outcome, 1)
	hooks.OnDone = func(name string, err error) { done <- outcome{name: name, err: err} }
	Start(job, req, hooks)
	return await(t, job, done)
}

// checkFailed: the run is failed, says why, and says no password.
func checkFailed(t *testing.T, o outcome, want string) {
	t.Helper()
	if o.err == nil || o.snap.Status != StatusFailed || !strings.Contains(o.err.Error(), want) || o.snap.Error != o.err.Error() {
		t.Fatalf("want a failure with %q: %v, %+v", want, o.err, o.snap)
	}
	for _, secret := range []string{nodePassword, cpPassword, k3sToken} {
		if strings.Contains(o.text()+o.snap.Error, secret) {
			t.Fatalf("%q is in the run's output:\n%s", secret, o.text())
		}
	}
}

func TestAJoinThatSucceeds(t *testing.T) {
	m := worker()
	m.lines = append(m.lines, "echo of "+nodePassword)
	f := &fleet{machines: map[string]*machine{nodeAddr: m}}
	var waited string
	o := startJoin(t, joinRequest(f), Hooks{
		ExistingNodes: func(context.Context) []NodeIdentity { return []NodeIdentity{{Name: "other"}} },
		WaitForNode:   func(_ context.Context, name string, _ LogFunc) error { waited = name; return nil },
	})
	if o.err != nil || o.name != "worker-1" || o.snap.Status != StatusSucceeded || o.snap.NodeName != "worker-1" {
		t.Fatalf("%v %q %+v", o.err, o.name, o.snap)
	}
	if waited != "worker-1" || m.closed != 1 || !strings.Contains(o.text(), "node worker-1 is Ready") || strings.Contains(o.text(), nodePassword) {
		t.Errorf("waited %q, closed %d:\n%s", waited, m.closed, o.text())
	}

	req := joinRequest(f)
	req.NodeName = "chosen"
	if o := startJoin(t, req, Hooks{}); o.err != nil || o.name != "chosen" || !strings.Contains(m.scripts[len(m.scripts)-1], "K3S_NODE_NAME='chosen'") {
		t.Errorf("a chosen node name: %q, %v", o.name, o.err)
	}
}

func TestAJoinThatFails(t *testing.T) {
	for name, c := range map[string]struct {
		change func(*Request, *Hooks, *machine)
		want   string
	}{
		"unknown provider": {func(r *Request, _ *Hooks, _ *machine) { r.Provider = "none" }, "unknown provider"},
		"no token":         {func(r *Request, _ *Hooks, _ *machine) { r.Token = "" }, "join token or control-plane"},
		"bad token":        {func(r *Request, _ *Hooks, _ *machine) { r.Token = "no spaces allowed" }, "unexpected format"},
		"no server":        {func(r *Request, _ *Hooks, _ *machine) { r.ServerURL = "" }, "server URL is required"},
		"loopback node":    {func(r *Request, _ *Hooks, _ *machine) { r.Node.Host = "127.0.0.1" }, "isn't allowed"},
		"no connection": {func(r *Request, _ *Hooks, _ *machine) {
			r.Node.Host = "192.0.2.99"
		}, "no route with [REDACTED]"},
		"preflight": {func(_ *Request, _ *Hooks, m *machine) { m.failOn = "uname" }, "preflight failed"},
		"collision": {func(_ *Request, h *Hooks, _ *machine) {
			h.ExistingNodes = func(context.Context) []NodeIdentity { return []NodeIdentity{{Name: "worker-1"}} }
		}, "preflight failed: a node named"},
		"prepare": {func(r *Request, _ *Hooks, m *machine) {
			r.Provider, r.Token, m.failOn = "kubeadm", goodJoin, "swapoff"
		}, "prepare failed"},
		"install": {func(_ *Request, _ *Hooks, m *machine) { m.failOn = "K3S_URL" }, "install failed"},
		"never ready": {func(_ *Request, h *Hooks, _ *machine) {
			h.WaitForNode = func(context.Context, string, LogFunc) error { return errors.New("never ready") }
		}, "never ready"},
	} {
		t.Run(name, func(t *testing.T) {
			m := worker()
			req, hooks := joinRequest(&fleet{machines: map[string]*machine{nodeAddr: m}}), Hooks{}
			c.change(&req, &hooks, m)
			o := startJoin(t, req, hooks)
			checkFailed(t, o, c.want)
			if o.snap.NodeName != "" {
				t.Errorf("a failed run names a node: %q", o.snap.NodeName)
			}
		})
	}
}

func viaControlPlane(f *fleet) Request {
	cp := target("192.0.2.20", cpPassword)
	req := joinRequest(f)
	req.Token, req.ServerURL, req.ControlPlane = "", "", &cp
	return req
}

func TestAJoinThatReadsItsTokenFromTheControlPlane(t *testing.T) {
	m, cp := worker(), &machine{capture: k3sToken}
	m.lines = append(m.lines, "token "+k3sToken+" password "+cpPassword)
	f := &fleet{machines: map[string]*machine{nodeAddr: m, cpAddr: cp}}
	o := startJoin(t, viaControlPlane(f), Hooks{})
	if o.err != nil {
		t.Fatal(o.err)
	}
	join := m.scripts[len(m.scripts)-1]
	if !strings.Contains(join, "K3S_URL='https://192.0.2.20:6443'") || !strings.Contains(join, k3sToken) {
		t.Errorf("join script:\n%s", join)
	}
	if !slices.Equal(f.dialed, []string{cpAddr, nodeAddr}) || cp.closed != 1 {
		t.Errorf("dialed %q, closed %d", f.dialed, cp.closed)
	}
	if strings.Contains(o.text(), k3sToken) || strings.Contains(o.text(), cpPassword) {
		t.Errorf("secrets in the log:\n%s", o.text())
	}

	req := viaControlPlane(f)
	req.ServerURL = "https://lb.example.com:443"
	if o := startJoin(t, req, Hooks{}); o.err != nil || !strings.Contains(m.scripts[len(m.scripts)-1], "K3S_URL='https://lb.example.com:443'") {
		t.Errorf("an explicit server URL: %v", o.err)
	}
}

func TestAControlPlaneThatFails(t *testing.T) {
	f := &fleet{machines: map[string]*machine{nodeAddr: worker()}}
	checkFailed(t, startJoin(t, viaControlPlane(f), Hooks{}), "control plane: no route with [REDACTED]")

	req := viaControlPlane(f)
	req.ControlPlane.Host = "127.0.0.1"
	checkFailed(t, startJoin(t, req, Hooks{}), "control plane: address")

	f.machines[cpAddr] = &machine{capture: k3sToken, failOn: "node-token"}
	checkFailed(t, startJoin(t, viaControlPlane(f), Hooks{}), "reading the join token")
}

func startCluster(t *testing.T, req ClusterRequest, register func(Secret, string) (string, error)) outcome {
	t.Helper()
	job, done := newJob(t), make(chan outcome, 1)
	StartCluster(job, req, ClusterHooks{
		Register: func(_ context.Context, kubeconfig Secret, serverURL string, _ LogFunc) (string, error) {
			return register(kubeconfig, serverURL)
		},
		OnDone: func(name string, err error) { done <- outcome{name: name, err: err} },
	})
	return await(t, job, done)
}

func TestAClusterRun(t *testing.T) {
	for _, c := range []struct {
		what, mode, address, serverURL, want string
		installs                             bool
	}{
		{"import", ModeImport, "", "", "https://192.0.2.10:6443", false},
		{"create", ModeCreate, "", "", "https://192.0.2.10:6443", true},
		{"another address", ModeImport, "k.example.com", "", "https://k.example.com:6443", false},
		{"a whole URL", ModeImport, "k.example.com", "https://lb:443", "https://lb:443", false},
	} {
		m := &machine{capture: "clusters: []"}
		f := &fleet{machines: map[string]*machine{nodeAddr: m}}
		var got string
		o := startCluster(t, ClusterRequest{Provider: "k3s", Mode: c.mode, Node: target("192.0.2.10", nodePassword), Address: c.address, ServerURL: c.serverURL, Dial: f.dial},
			func(kubeconfig Secret, serverURL string) (string, error) {
				got = serverURL
				return "registered-" + kubeconfig.Reveal(), nil
			})
		if o.err != nil || o.name != "registered-clusters: []" || o.snap.Status != StatusSucceeded || got != c.want || m.closed != 1 {
			t.Errorf("%s: %v %q %q", c.what, o.err, o.name, got)
		}
		if installed := strings.Contains(strings.Join(m.scripts, ""), "--tls-san"); installed != c.installs {
			t.Errorf("%s: installed %v", c.what, installed)
		}
	}
}

func TestAClusterRunThatFails(t *testing.T) {
	for name, c := range map[string]struct {
		change func(*ClusterRequest, *machine)
		want   string
	}{
		"unknown provider": {func(r *ClusterRequest, _ *machine) { r.Provider = "none" }, "unknown provider"},
		"unknown mode":     {func(r *ClusterRequest, _ *machine) { r.Mode = "other" }, `unknown mode "other"`},
		"loopback":         {func(r *ClusterRequest, _ *machine) { r.Node.Host = "127.0.0.1" }, "isn't allowed"},
		"no connection":    {func(r *ClusterRequest, _ *machine) { r.Node.Host = "192.0.2.99" }, "no route with [REDACTED]"},
		"preflight":        {func(_ *ClusterRequest, m *machine) { m.failOn = "uname" }, "preflight failed"},
		"prepare": {func(r *ClusterRequest, m *machine) {
			r.Provider, m.failOn = "kubeadm", "swapoff"
		}, "prepare failed"},
		"install":    {func(_ *ClusterRequest, m *machine) { m.failOn = "--tls-san" }, "install failed"},
		"kubeconfig": {func(_ *ClusterRequest, m *machine) { m.failOn = "cat /etc" }, "reading /etc/rancher"},
		"register":   {func(_ *ClusterRequest, m *machine) { m.capture = "clusters: refuse" }, "refused [REDACTED]"},
	} {
		t.Run(name, func(t *testing.T) {
			m := &machine{capture: "clusters: []"}
			f := &fleet{machines: map[string]*machine{nodeAddr: m}}
			req := ClusterRequest{Provider: "k3s", Mode: ModeCreate, Node: target("192.0.2.10", nodePassword), Dial: f.dial}
			c.change(&req, m)
			o := startCluster(t, req, func(kubeconfig Secret, _ string) (string, error) {
				if strings.Contains(kubeconfig.Reveal(), "refuse") {
					return "half-done", errors.New("refused " + nodePassword)
				}
				return "ok", nil
			})
			checkFailed(t, o, c.want)
		})
	}
}

func TestAResetRun(t *testing.T) {
	reset := func(change func(*ResetRequest, *machine)) (outcome, *machine) {
		m := &machine{lines: []string{"saw " + nodePassword}}
		f := &fleet{machines: map[string]*machine{nodeAddr: m}}
		req := ResetRequest{Provider: "k3s", Node: target("192.0.2.10", nodePassword), Dial: f.dial}
		change(&req, m)
		job, done := newJob(t), make(chan outcome, 1)
		StartReset(job, req, func(err error) { done <- outcome{err: err} })
		return await(t, job, done), m
	}
	o, m := reset(func(*ResetRequest, *machine) {})
	if o.err != nil || o.snap.Status != StatusSucceeded || m.closed != 1 || len(m.scripts) != 1 || strings.Contains(o.text(), nodePassword) {
		t.Errorf("%v %+v", o.err, o.snap)
	}
	for want, change := range map[string]func(*ResetRequest, *machine){
		"unknown provider":         func(r *ResetRequest, _ *machine) { r.Provider = "none" },
		"isn't allowed":            func(r *ResetRequest, _ *machine) { r.Node.Host = "127.0.0.1" },
		"no route with [REDACTED]": func(r *ResetRequest, _ *machine) { r.Node.Host = "192.0.2.99" },
		"reset failed":             func(_ *ResetRequest, m *machine) { m.failOn = "uninstall" },
	} {
		o, _ := reset(change)
		checkFailed(t, o, want)
	}
}

// Without a Dial of its own a request goes over SSH: with a context already over, that fails to connect.
func TestARunWithoutADialUsesSSH(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	log := func(string) {}
	req := joinRequest(nil)
	req.Dial = nil
	_, joinErr := run(ctx, newJob(t), NewRedactor(), req, Hooks{}, log)
	_, clusterErr := runCluster(ctx, newJob(t), ClusterRequest{Provider: "k3s", Mode: ModeImport, Node: req.Node}, ClusterHooks{}, log)
	resetErr := runReset(ctx, newJob(t), ResetRequest{Provider: "k3s", Node: req.Node}, log)
	for _, err := range []error{joinErr, clusterErr, resetErr} {
		if !errors.Is(err, errUnreachable) {
			t.Error(err)
		}
	}
}
