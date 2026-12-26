package stream

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"golang.org/x/crypto/ssh"

	"github.com/f1nn17/vinaire/backend/internal/authn"
	"github.com/f1nn17/vinaire/backend/internal/clusters"
	"github.com/f1nn17/vinaire/backend/internal/originrule"
	"github.com/f1nn17/vinaire/backend/internal/provision"
)

// testSSH is a small SSH server: it accepts one password or one public key, and its shell either floods the
// client with output or just records what is typed.
type testSSH struct {
	address, fingerprint string
	flood                bool
	logins               atomic.Int32 // authentication attempts
	closed               chan struct{}
	mu                   sync.Mutex
	typed                strings.Builder
}

func (s *testSSH) received() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.typed.String()
}

func newTestSSH(t *testing.T, flood bool, clientKey ssh.PublicKey) *testSSH {
	t.Helper()
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	host, err := ssh.NewSignerFromKey(private)
	if err != nil {
		t.Fatal(err)
	}
	s := &testSSH{flood: flood, fingerprint: ssh.FingerprintSHA256(host.PublicKey()), closed: make(chan struct{}, 8)}
	cfg := &ssh.ServerConfig{
		PasswordCallback: func(_ ssh.ConnMetadata, pw []byte) (*ssh.Permissions, error) {
			s.logins.Add(1)
			if string(pw) == "right" {
				return nil, nil
			}
			return nil, errors.New("no")
		},
		PublicKeyCallback: func(_ ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			s.logins.Add(1)
			if clientKey != nil && string(key.Marshal()) == string(clientKey.Marshal()) {
				return nil, nil
			}
			return nil, errors.New("no")
		},
	}
	cfg.AddHostKey(host)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	s.address = l.Addr().String()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go s.serve(c, cfg)
		}
	}()
	return s
}

func (s *testSSH) serve(c net.Conn, cfg *ssh.ServerConfig) {
	defer c.Close()
	conn, channels, requests, err := ssh.NewServerConn(c, cfg)
	if err != nil {
		return
	}
	go ssh.DiscardRequests(requests)
	go func() {
		for nc := range channels {
			ch, reqs, err := nc.Accept()
			if err != nil {
				return
			}
			go func() {
				for r := range reqs {
					_ = r.Reply(true, nil)
					if r.Type != "shell" {
						continue
					}
					if s.flood {
						go func() {
							block := []byte(strings.Repeat("x", 32<<10))
							for {
								if _, err := ch.Write(block); err != nil {
									return
								}
							}
						}()
					}
					go func() {
						buf := make([]byte, 1024)
						for {
							n, err := ch.Read(buf)
							s.mu.Lock()
							s.typed.Write(buf[:n])
							s.mu.Unlock()
							if err != nil {
								return
							}
						}
					}()
				}
			}()
		}
	}()
	_ = conn.Wait()
	s.closed <- struct{}{}
}

type testGate struct {
	target provision.NodeTerminalTarget
	counts *gateCounts
	entry  *clusters.Entry // the cluster the terminal is opened on (none: no rights are re-checked)
	hang   bool            // Prepare waits until its context ends: a cluster that accepts and says nothing
}

// gateCounts is what the metrics would have been told.
type gateCounts struct {
	mu              sync.Mutex
	refused, closed []string
}

func (c *gateCounts) add(dst *[]string, reason string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	*dst = append(*dst, reason)
}

func (c *gateCounts) get() (refused, closed []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.refused), slices.Clone(c.closed)
}

func (g testGate) Refused(reason string) {
	if g.counts != nil {
		g.counts.add(&g.counts.refused, reason)
	}
}

func (g testGate) Closed(reason string) {
	if g.counts != nil {
		g.counts.add(&g.counts.closed, reason)
	}
}

func (g testGate) Authorize(http.ResponseWriter, *http.Request) (*clusters.Entry, bool) {
	return g.entry, true
}

func (g testGate) Prepare(ctx context.Context, _ *http.Request, _ []byte) (provision.NodeTerminalTarget, error) {
	if g.hang {
		<-ctx.Done()
		return provision.NodeTerminalTarget{}, errors.New("couldn't list the cluster's nodes")
	}
	return g.target, nil
}

type auditRecords struct {
	mu   sync.Mutex
	list map[string]map[string]any
}

func (a *auditRecords) detail(action string) (map[string]any, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	d, ok := a.list[action]
	return d, ok
}

func (a *auditRecords) wait(t *testing.T, action string) map[string]any {
	t.Helper()
	for start := time.Now(); time.Since(start) < 8*time.Second; time.Sleep(10 * time.Millisecond) {
		if d, ok := a.detail(action); ok {
			return d
		}
	}
	t.Fatalf("no %q in the audit trail", action)
	return nil
}

// startTerminal serves the terminal for target and opens it as a signed-in person, sending the first message.
func startTerminal(t *testing.T, target provision.NodeTerminalTarget) (*websocket.Conn, *authn.Manager, *auditRecords) {
	t.Helper()
	c, mgr, records, _ := startCountedTerminal(t, target)
	return c, mgr, records
}

func startCountedTerminal(t *testing.T, target provision.NodeTerminalTarget) (*websocket.Conn, *authn.Manager, *auditRecords, *gateCounts) {
	t.Helper()
	counts := &gateCounts{}
	c, mgr, records := serveTerminal(t, testGate{target: target, counts: counts})
	return c, mgr, records, counts
}

func serveTerminal(t *testing.T, gate testGate) (*websocket.Conn, *authn.Manager, *auditRecords) {
	t.Helper()
	mgr, err := authn.NewManager(context.Background(), authn.ManagerConfig{AuthMode: "token"})
	if err != nil {
		t.Fatal(err)
	}
	_ = mgr.Sessions.Create(&authn.Session{ID: "s-live", K8sToken: "t", ExpiresAt: time.Now().Add(time.Hour)})
	records := &auditRecords{list: map[string]map[string]any{}}
	handler := ServeNodeTerminal(nil, mgr, originrule.Rule{}, gate, func(action, _, _ string, detail map[string]any) {
		records.mu.Lock()
		defer records.mu.Unlock()
		records.list[action] = detail
	})
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	h := http.Header{}
	h.Add("Cookie", "vinaire_session=s-live")
	c, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), h)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	if err := c.WriteMessage(websocket.TextMessage, []byte("{}")); err != nil {
		t.Fatal(err)
	}
	return c, mgr, records
}

func passwordTarget(address, fingerprint, password string) provision.NodeTerminalTarget {
	return provision.NodeTerminalTarget{
		Host: "node", Port: 22, Address: address, AuthType: "password", Fingerprint: fingerprint, Cols: 80, Rows: 24,
		Creds: provision.Credentials{Username: "tester", Password: provision.Secret(password)},
	}
}

func openTerminals() int {
	nodeTerminals.Lock()
	defer nodeTerminals.Unlock()
	return nodeTerminals.total
}

func waitNoTerminals(t *testing.T) {
	t.Helper()
	for start := time.Now(); openTerminals() != 0; time.Sleep(10 * time.Millisecond) {
		if time.Since(start) > 5*time.Second {
			t.Fatalf("%d terminal slot(s) still taken", openTerminals())
		}
	}
}

// silentNode accepts TCP and never says anything.
func silentNode(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var held []net.Conn
	t.Cleanup(func() {
		_ = l.Close()
		mu.Lock()
		defer mu.Unlock()
		for _, c := range held {
			_ = c.Close()
		}
	})
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			held = append(held, c)
			mu.Unlock()
		}
	}()
	return l.Addr().String()
}

// A revoked session closes SSH at once, even when the browser has stopped reading (audit VNR-21).
func TestARevokedNodeTerminalClosesSSHThoughTheBrowserDoesNotRead(t *testing.T) {
	defer setSessionCheckInterval(20 * time.Millisecond)()
	node := newTestSSH(t, true, nil)
	c, mgr, records := startTerminal(t, passwordTarget(node.address, node.fingerprint, "right"))
	records.wait(t, "node-terminal")
	time.Sleep(time.Second) // the client reads nothing: the output backs up into the socket
	mgr.Sessions.Delete("s-live")
	select {
	case <-node.closed:
	case <-time.After(6 * time.Second):
		t.Fatal("the SSH connection stayed open after the session was revoked")
	}
	_ = c.WriteMessage(websocket.TextMessage, []byte(`{"type":"stdin","data":"after-revoke"}`))
	ended := records.wait(t, "node-terminal-ended")
	if ended["closed_by"] != ReasonSessionEnded {
		t.Errorf("closed_by = %v", ended["closed_by"])
	}
	if strings.Contains(node.received(), "after-revoke") {
		t.Error("input after the revoke reached the node")
	}
	waitNoTerminals(t)
}

// A node that accepts TCP and says nothing does not hold a slot for ever (audit VNR-22).
func TestASilentNodeDoesNotKeepATerminalSlot(t *testing.T) {
	old := nodeTerminalDialTimeout
	nodeTerminalDialTimeout = time.Second
	defer func() { nodeTerminalDialTimeout = old }()
	c, _, records := startTerminal(t, passwordTarget(silentNode(t), "SHA256:x", "right"))
	_ = c.SetReadDeadline(time.Now().Add(6 * time.Second))
	if _, msg, err := c.ReadMessage(); err != nil {
		t.Fatalf("no answer about a silent node: %v", err)
	} else if len(msg) == 0 {
		t.Fatal("empty answer")
	}
	if reason := records.wait(t, "node-terminal-failed")["reason"]; reason != "timeout" {
		t.Errorf("reason = %v", reason)
	}
	waitNoTerminals(t)
}

// Leaving while Vinaire is still connecting frees the slot at once.
func TestLeavingWhileConnectingFreesTheTerminalSlot(t *testing.T) {
	c, _, _ := startTerminal(t, passwordTarget(silentNode(t), "SHA256:x", "right"))
	for start := time.Now(); openTerminals() == 0; time.Sleep(10 * time.Millisecond) {
		if time.Since(start) > 3*time.Second {
			t.Fatal("the terminal was never opened")
		}
	}
	time.Sleep(200 * time.Millisecond)
	_ = c.Close()
	waitNoTerminals(t)
}

// A host key other than the confirmed one is refused before any credential is sent.
func TestTheNodeTerminalRefusesAnotherHostKeyBeforeThePasswordIsSent(t *testing.T) {
	node := newTestSSH(t, false, nil)
	_, _, records := startTerminal(t, passwordTarget(node.address, "SHA256:somethingelse", "right"))
	if reason := records.wait(t, "node-terminal-failed")["reason"]; reason != "host-key" {
		t.Errorf("reason = %v", reason)
	}
	if n := node.logins.Load(); n != 0 {
		t.Errorf("%d authentication attempt(s) with an unconfirmed host key", n)
	}
	waitNoTerminals(t)
}

func TestTheNodeTerminalSaysAWrongPasswordIsAnAuthFailure(t *testing.T) {
	node := newTestSSH(t, false, nil)
	_, _, records := startTerminal(t, passwordTarget(node.address, node.fingerprint, "wrong"))
	if reason := records.wait(t, "node-terminal-failed")["reason"]; reason != "auth" {
		t.Errorf("reason = %v", reason)
	}
}

func TestTheNodeTerminalLogsInWithAKey(t *testing.T) {
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(private)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(private, "")
	if err != nil {
		t.Fatal(err)
	}
	node := newTestSSH(t, false, signer.PublicKey())
	target := passwordTarget(node.address, node.fingerprint, "")
	target.AuthType = "key"
	target.Creds = provision.Credentials{Username: "tester", PrivateKey: provision.Secret(pem.EncodeToMemory(block))}
	c, _, records := startTerminal(t, target)
	records.wait(t, "node-terminal")
	_ = c.WriteMessage(websocket.TextMessage, []byte(`{"type":"stdin","data":"id\n"}`))
	for start := time.Now(); !strings.Contains(node.received(), "id"); time.Sleep(10 * time.Millisecond) {
		if time.Since(start) > 3*time.Second {
			t.Fatal("what was typed did not reach the node")
		}
	}
}

func TestNodeTerminalLimits(t *testing.T) {
	waitNoTerminals(t) // slots of the tests above are released as their sockets close
	var releases []func()
	defer func() {
		for _, r := range releases {
			r()
		}
	}()
	take := func(who string) bool {
		release, refused := takeNodeTerminal(who)
		if refused == "" {
			releases = append(releases, release)
		}
		return refused == ""
	}
	if !take("a") || !take("a") || take("a") {
		t.Fatal("one person may have exactly two")
	}
	if !take("b") || !take("b") || !take("c") || take("d") {
		t.Fatal("there may be exactly five in all")
	}
	// the metric's words say which limit it was, and the gauge what is taken
	if _, refused := takeNodeTerminal("d"); refused != provision.TerminalLimitTotal {
		t.Errorf("a full replica said %q", refused)
	}
	if open, limit := NodeTerminalSlots(); open != 5 || limit != 5 {
		t.Errorf("slots = %d of %d", open, limit)
	}
}

// Roadmap Phase 141: what the metrics are told - a failed login by its word, a terminal the guard closed by the guard's.
func TestTheNodeTerminalIsCountedByFixedWords(t *testing.T) {
	defer setSessionCheckInterval(20 * time.Millisecond)()
	waitNoTerminals(t)
	node := newTestSSH(t, false, nil)
	_, _, records, counts := startCountedTerminal(t, passwordTarget(node.address, node.fingerprint, "wrong"))
	records.wait(t, "node-terminal-failed")
	waitNoTerminals(t)
	if refused, _ := counts.get(); !slices.Equal(refused, []string{"auth"}) {
		t.Errorf("a wrong password was counted as %v", refused)
	}

	_, mgr, records, counts := startCountedTerminal(t, passwordTarget(node.address, node.fingerprint, "right"))
	records.wait(t, "node-terminal")
	mgr.Sessions.Delete("s-live")
	records.wait(t, "node-terminal-ended")
	waitNoTerminals(t)
	refused, closed := counts.get()
	if len(refused) != 0 || !slices.Equal(closed, []string{ReasonSessionEnded}) {
		t.Errorf("a revoked session was counted as refused %v, closed %v", refused, closed)
	}
	for _, r := range append(refused, closed...) {
		if !slices.Contains(append(slices.Clone(provision.TerminalRefusalReasons), GuardReasons...), r) {
			t.Errorf("%q is not in the fixed lists", r)
		}
	}
}

// A cluster that does not answer the node list does not hold a slot: not after the browser left, not after the
// session was revoked, and not for ever while both stay (audit VNR-25).
func TestASilentClusterDoesNotKeepATerminalSlot(t *testing.T) {
	defer setSessionCheckInterval(20 * time.Millisecond)()
	old := nodeTerminalPrepareTimeout
	defer func() { nodeTerminalPrepareTimeout = old }()

	cases := []struct {
		name          string
		limit         time.Duration
		end           func(*websocket.Conn, *authn.Manager)
		refused, shut []string
	}{
		{"the browser leaves", time.Minute, func(c *websocket.Conn, _ *authn.Manager) { _ = c.Close() }, []string{provision.TerminalAbandoned}, nil},
		{"the session is revoked", time.Minute, func(_ *websocket.Conn, m *authn.Manager) { m.Sessions.Delete("s-live") }, nil, []string{ReasonSessionEnded}},
		{"nobody does anything", 300 * time.Millisecond, func(*websocket.Conn, *authn.Manager) {}, []string{"timeout"}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			waitNoTerminals(t)
			nodeTerminalPrepareTimeout = tc.limit
			counts := &gateCounts{}
			c, mgr, _ := serveTerminal(t, testGate{counts: counts, hang: true})
			for start := time.Now(); openTerminals() == 0; time.Sleep(10 * time.Millisecond) {
				if time.Since(start) > 3*time.Second {
					t.Fatal("the terminal was never opened")
				}
			}
			tc.end(c, mgr)
			if tc.shut != nil { // the guard ended it: the person is told why, not what the cancelled question said
				if got := strings.Join(readAll(t, c), "\n"); got != "[session closed: "+ReasonSessionEnded+"]" {
					t.Errorf("the person is told %q", got)
				}
			}
			waitNoTerminals(t)
			refused, closed := counts.get()
			if !slices.Equal(refused, tc.refused) || !slices.Equal(closed, tc.shut) {
				t.Errorf("counted as refused %v, closed %v; want %v, %v", refused, closed, tc.refused, tc.shut)
			}
		})
	}
}
