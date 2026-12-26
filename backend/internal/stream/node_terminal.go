package stream

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/f1nn17/vinaire/backend/internal/originrule"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	authzv1 "k8s.io/api/authorization/v1"

	auditlog "github.com/f1nn17/vinaire/backend/internal/audit"
	"github.com/f1nn17/vinaire/backend/internal/authn"
	"github.com/f1nn17/vinaire/backend/internal/clusters"
	"github.com/f1nn17/vinaire/backend/internal/provision"
	"github.com/f1nn17/vinaire/backend/internal/safego"
)

// NodeTerminalGate is what the API layer decides for the node terminal: who may open one, and to where.
type NodeTerminalGate interface {
	// Authorize answers the request itself (and returns false) unless the caller may open a terminal.
	Authorize(w http.ResponseWriter, r *http.Request) (entry *clusters.Entry, ok bool)
	// Prepare checks the first message: the login and a server that is a node of the cluster.
	Prepare(ctx context.Context, r *http.Request, first []byte) (provision.NodeTerminalTarget, error)
	// Refused and Closed count a terminal that was not opened and one the guard closed (Roadmap Phase 141). The reason is
	// one of the fixed words of package provision and of guard.go.
	Refused(reason string)
	Closed(reason string)
}

const (
	nodeTerminalPerPerson = 2
	nodeTerminalTotal     = 5
)

// How long connecting to the node may take, handshake and shell included (a variable so tests can shorten it).
var nodeTerminalDialTimeout = 30 * time.Second

// How long the cluster has to answer what Prepare asks it (a variable so tests can shorten it).
var nodeTerminalPrepareTimeout = 15 * time.Second

var nodeTerminals = struct {
	sync.Mutex
	total  int
	people map[string]int
}{people: map[string]int{}}

// NodeTerminalSlots is how many node terminals are open on this replica and how many it takes.
func NodeTerminalSlots() (open, limit int) {
	nodeTerminals.Lock()
	defer nodeTerminals.Unlock()
	return nodeTerminals.total, nodeTerminalTotal
}

// takeNodeTerminal takes a slot; refused is the metric's word when there is none.
func takeNodeTerminal(who string) (release func(), refused string) {
	nodeTerminals.Lock()
	defer nodeTerminals.Unlock()
	if nodeTerminals.total >= nodeTerminalTotal {
		return nil, provision.TerminalLimitTotal
	}
	if nodeTerminals.people[who] >= nodeTerminalPerPerson {
		return nil, provision.TerminalLimitPerson
	}
	nodeTerminals.total++
	nodeTerminals.people[who]++
	return func() {
		nodeTerminals.Lock()
		defer nodeTerminals.Unlock()
		nodeTerminals.total--
		if nodeTerminals.people[who]--; nodeTerminals.people[who] <= 0 {
			delete(nodeTerminals.people, who)
		}
	}, ""
}

// ServeNodeTerminal bridges a WebSocket to a login shell over SSH on one of the cluster's nodes. The credentials
// are the first message on the socket (never the URL), live only for this connection and are never logged. The
// rights in the shell are the SSH account's, not the caller's in Kubernetes. Start, failure and end are audited;
// what is typed is not.
func ServeNodeTerminal(registry *clusters.Registry, auth *authn.Manager, origins originrule.Rule, gate NodeTerminalGate, audit AuditFunc) http.HandlerFunc {
	upgrader := websocket.Upgrader{CheckOrigin: originChecker(origins)}
	idleLimit, maxLifetime := execLimits()

	return func(w http.ResponseWriter, r *http.Request) {
		sess, ok := auth.Authenticate(r)
		if !ok {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		entry, ok := gate.Authorize(w, r)
		if !ok {
			return
		}
		release, refused := takeNodeTerminal(sess.OwnerKey())
		if refused != "" {
			gate.Refused(refused)
			http.Error(w, "too many node terminals are open", http.StatusTooManyRequests)
			return
		}
		defer release()

		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			gate.Refused(provision.TerminalHandshake)
			slog.Error("node terminal: websocket upgrade failed", "error", err)
			return
		}
		defer conn.Close()
		out := &wsWriter{conn: conn}

		conn.SetReadLimit(64 << 10)
		_ = conn.SetReadDeadline(time.Now().Add(30 * time.Second))
		_, first, err := conn.ReadMessage()
		if err != nil {
			gate.Refused(provision.TerminalAbandoned)
			return
		}
		_ = conn.SetReadDeadline(time.Time{})

		// The session is watched and the socket is read before anything is asked of the cluster or the node, so
		// leaving or losing the session ends the attempt and frees the slot.
		// What opening one asks of the cluster: the right to create nodes, and the node list the address comes from.
		ctx, g := newStreamGuard(r.Context(), auth, sess, registry, r.URL.Query().Get("cluster"), entry, idleLimit, maxLifetime,
			authzv1.ResourceAttributes{Verb: "create", Resource: "nodes"}, authzv1.ResourceAttributes{Verb: "list", Resource: "nodes"})
		defer g.cancel()

		// Once the session is over, SSH goes first and at once; the browser gets a moment to take the last words,
		// then the socket is closed under whatever is still writing to it.
		var live terminalShell
		defer context.AfterFunc(ctx, func() {
			defer safego.Recover(safego.NodeTerminal)
			// scheduled first, so that the socket is closed even if closing the shell fails
			time.AfterFunc(nodeTerminalFarewell, func() {
				defer safego.Recover(safego.NodeTerminal)
				_ = conn.Close()
			})
			live.close()
		})()

		// the client: keys and resizes, until it goes
		go func() {
			defer g.cancel()
			defer safego.Recover(safego.NodeTerminal)
			for {
				_, data, err := conn.ReadMessage()
				if err != nil {
					return
				}
				var msg execControlMessage
				if ctx.Err() != nil || json.Unmarshal(data, &msg) != nil {
					continue // nothing typed after the session ended reaches the node
				}
				switch msg.Type {
				case "stdin":
					g.Touch()
					if shell := live.get(); shell != nil {
						if _, err := shell.Write([]byte(msg.Data)); err != nil {
							return
						}
					}
				case "resize":
					live.resize(int(msg.Cols), int(msg.Rows))
				}
			}
		}()

		prepareCtx, cancelPrepare := context.WithTimeout(ctx, nodeTerminalPrepareTimeout)
		defer cancelPrepare()
		target, err := gate.Prepare(prepareCtx, r, first)
		clear(first)
		if err != nil {
			switch reason := g.Reason(); {
			case reason != "": // the guard ended it
				gate.Closed(reason)
			case ctx.Err() != nil:
				gate.Refused(provision.TerminalAbandoned)
			case prepareCtx.Err() != nil:
				gate.Refused("timeout")
				err = errors.New("the cluster did not answer in time")
			default:
				gate.Refused(provision.TerminalRequest)
			}
			_ = out.writeText(failureWords(g, err))
			return
		}

		who := sess.Username
		if who == "" {
			who = sess.OwnerKey()
		}
		record := func(action string, extra map[string]any) {
			if audit == nil {
				return
			}
			detail := map[string]any{
				"host": target.Host, "port": target.Port, "username": target.Creds.Username, "authType": target.AuthType,
				"cluster": r.URL.Query().Get("cluster"), "remote_addr": r.RemoteAddr,
				auditlog.DetailSubject: sess.OwnerKey(),
			}
			if sess.KubernetesUser != "" {
				detail[auditlog.DetailKubernetesUser] = sess.KubernetesUser
			}
			for k, v := range extra {
				detail[k] = v
			}
			audit(action, net.JoinHostPort(target.Host, strconv.Itoa(target.Port)), who, detail)
		}

		dialCtx, cancelDial := context.WithTimeout(ctx, nodeTerminalDialTimeout)
		defer cancelDial()
		shell, err := provision.OpenShell(dialCtx, target.Address, target.Creds, target.Fingerprint, target.Cols, target.Rows, out)
		if err != nil {
			switch reason := g.Reason(); {
			case reason != "": // the guard ended it while it was connecting
				gate.Closed(reason)
			case ctx.Err() != nil:
				gate.Refused(provision.TerminalAbandoned)
			default:
				gate.Refused(provision.FailureReason(err))
			}
			record("node-terminal-failed", map[string]any{"reason": provision.FailureReason(err)})
			_ = out.writeText(failureWords(g, err))
			return
		}
		defer shell.Close()
		live.set(shell)
		if ctx.Err() != nil {
			shell.Close() // the session ended between connecting and here
		}
		started := time.Now()
		record("node-terminal", nil)

		done := make(chan struct{})
		go func() {
			defer close(done)
			defer safego.Recover(safego.NodeTerminal)
			_ = shell.Wait()
		}()
		select {
		case <-done:
		case <-ctx.Done():
		}
		// on record before anything is written to a socket that may not be read
		reason := g.Reason()
		extra := map[string]any{"duration_s": int(time.Since(started).Seconds())}
		if reason != "" {
			extra["closed_by"] = reason
			gate.Closed(reason)
		}
		record("node-terminal-ended", extra)
		switch {
		case reason != "":
			_ = out.writeText("\r\n[session closed: " + reason + "]\r\n")
		case ctx.Err() == nil:
			_ = out.writeText("\r\n[session ended]\r\n")
		}
	}
}

// failureWords is what a person is told when the terminal did not open. If the guard ended the attempt, err is only
// what the cancelled step said ("context canceled"): the reason is the guard's.
func failureWords(g *guard, err error) string {
	if reason := g.Reason(); reason != "" {
		return "\r\n[session closed: " + reason + "]\r\n"
	}
	return err.Error() + "\r\n"
}

// How long the browser has to take the last message once the session is over.
const nodeTerminalFarewell = 2 * time.Second

// terminalShell is the shell the client's messages go to, once there is one. A size that arrives while Vinaire
// is still connecting is kept for it.
type terminalShell struct {
	mu         sync.Mutex
	shell      *provision.Shell
	cols, rows int
}

func (t *terminalShell) set(s *provision.Shell) {
	t.mu.Lock()
	t.shell = s
	cols, rows := t.cols, t.rows
	t.mu.Unlock()
	if cols > 0 {
		_ = s.Resize(cols, rows)
	}
}

func (t *terminalShell) get() *provision.Shell {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.shell
}

func (t *terminalShell) resize(cols, rows int) {
	t.mu.Lock()
	t.cols, t.rows = cols, rows
	s := t.shell
	t.mu.Unlock()
	if s != nil {
		_ = s.Resize(cols, rows)
	}
}

func (t *terminalShell) close() {
	if s := t.get(); s != nil {
		s.Close()
	}
}
