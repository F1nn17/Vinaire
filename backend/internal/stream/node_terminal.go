package stream

import (
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	auditlog "github.com/f1nn17/vinaire/backend/internal/audit"
	"github.com/f1nn17/vinaire/backend/internal/authn"
	"github.com/f1nn17/vinaire/backend/internal/clusters"
	"github.com/f1nn17/vinaire/backend/internal/provision"
)

// NodeTerminalGate is what the API layer decides for the node terminal: who may open one, and to where.
type NodeTerminalGate interface {
	// Authorize answers the request itself (and returns false) unless the caller may open a terminal.
	Authorize(w http.ResponseWriter, r *http.Request) (entry *clusters.Entry, ok bool)
	// Prepare checks the first message: the login and a server that is a node of the cluster.
	Prepare(ctx context.Context, r *http.Request, first []byte) (provision.NodeTerminalTarget, error)
}

const (
	nodeTerminalPerPerson = 2
	nodeTerminalTotal     = 5
)

var nodeTerminals = struct {
	sync.Mutex
	total  int
	people map[string]int
}{people: map[string]int{}}

func takeNodeTerminal(who string) (release func(), ok bool) {
	nodeTerminals.Lock()
	defer nodeTerminals.Unlock()
	if nodeTerminals.total >= nodeTerminalTotal || nodeTerminals.people[who] >= nodeTerminalPerPerson {
		return nil, false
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
	}, true
}

// ServeNodeTerminal bridges a WebSocket to a login shell over SSH on one of the cluster's nodes. The credentials
// are the first message on the socket (never the URL), live only for this connection and are never logged. The
// rights in the shell are the SSH account's, not the caller's in Kubernetes. Start, failure and end are audited;
// what is typed is not.
func ServeNodeTerminal(registry *clusters.Registry, auth *authn.Manager, allowedOrigins []string, gate NodeTerminalGate, audit AuditFunc) http.HandlerFunc {
	upgrader := websocket.Upgrader{CheckOrigin: originChecker(allowedOrigins)}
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
		release, ok := takeNodeTerminal(sess.OwnerKey())
		if !ok {
			http.Error(w, "too many node terminals are open", http.StatusTooManyRequests)
			return
		}
		defer release()

		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			slog.Error("node terminal: websocket upgrade failed", "error", err)
			return
		}
		defer conn.Close()
		out := &wsWriter{conn: conn}

		conn.SetReadLimit(64 << 10)
		_ = conn.SetReadDeadline(time.Now().Add(30 * time.Second))
		_, first, err := conn.ReadMessage()
		if err != nil {
			return
		}
		_ = conn.SetReadDeadline(time.Time{})
		target, err := gate.Prepare(r.Context(), r, first)
		clear(first)
		if err != nil {
			_ = out.writeText(err.Error() + "\r\n")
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

		ctx, g := newGuardReason(r.Context(), streamCheck(auth, sess, registry, r.URL.Query().Get("cluster"), entry), idleLimit, maxLifetime)
		defer g.cancel()

		dialCtx, cancelDial := context.WithTimeout(ctx, 30*time.Second)
		defer cancelDial()
		shell, err := provision.OpenShell(dialCtx, target.Address, target.Creds, target.Fingerprint, target.Cols, target.Rows, out)
		if err != nil {
			record("node-terminal-failed", nil)
			_ = out.writeText(err.Error() + "\r\n")
			return
		}
		defer shell.Close()
		started := time.Now()
		record("node-terminal", nil)
		defer func() {
			extra := map[string]any{"duration_s": int(time.Since(started).Seconds())}
			if reason := g.Reason(); reason != "" {
				extra["closed_by"] = reason
			}
			record("node-terminal-ended", extra)
		}()

		go func() { // the client: keys and resizes, until it goes
			defer g.cancel()
			for {
				_, data, err := conn.ReadMessage()
				if err != nil {
					return
				}
				var msg execControlMessage
				if json.Unmarshal(data, &msg) != nil {
					continue
				}
				switch msg.Type {
				case "stdin":
					g.Touch()
					if _, err := shell.Write([]byte(msg.Data)); err != nil {
						return
					}
				case "resize":
					_ = shell.Resize(int(msg.Cols), int(msg.Rows))
				}
			}
		}()

		done := make(chan struct{})
		go func() { _ = shell.Wait(); close(done) }()
		select {
		case <-done:
			_ = out.writeText("\r\n[session ended]\r\n")
		case <-ctx.Done():
			if reason := g.Reason(); reason != "" {
				_ = out.writeText("\r\n[session closed: " + reason + "]\r\n")
			}
		}
	}
}
