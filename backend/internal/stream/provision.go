package stream

import (
	"github.com/f1nn17/vinaire/backend/internal/originrule"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/gorilla/websocket"

	auditlog "github.com/f1nn17/vinaire/backend/internal/audit"
	"github.com/f1nn17/vinaire/backend/internal/authn"
	"github.com/f1nn17/vinaire/backend/internal/provision"
	"github.com/f1nn17/vinaire/backend/internal/safego"
)

// ServeProvision streams a node-provisioning run's progress (Roadmap Phase 30)
// over a WebSocket: first everything logged so far (so a reconnecting client
// catches up — `?after=<seq>` skips what it already has), then live events
// until the run ends. Only the identity that started the run can watch it. The
// stream carries progress text only; credentials never pass through here (they
// arrive once, in the POST body that started the run).
//
// Like every stream it ends with its session (guard.go): the person is told why in a last line, and the cut is audited
// as provision-watch-ended. Only the watching ends — the run goes on. It is bound to no cluster entry: it reads the run's
// log from memory and holds no cluster credential.
func ServeProvision(reg *provision.Registry, auth *authn.Manager, origins originrule.Rule, audit AuditFunc) http.HandlerFunc {
	upgrader := websocket.Upgrader{CheckOrigin: originChecker(origins)}

	return func(w http.ResponseWriter, r *http.Request) {
		sess, ok := auth.Authenticate(r)
		if !ok {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		job, ok := reg.Get(chi.URLParam(r, "id"), sess.OwnerKey())
		if !ok {
			http.Error(w, "no such provisioning run", http.StatusNotFound)
			return
		}
		after := -1
		if v := r.URL.Query().Get("after"); v != "" {
			if n, err := strconv.Atoi(v); err == nil {
				after = n
			}
		}

		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			slog.Error("provision: websocket upgrade failed", "error", err)
			return
		}
		defer conn.Close()

		replay, live, cancel := job.Subscribe(after)
		defer cancel()

		started := time.Now()
		ctx, g := newGuard(r.Context(), sessionAlive(auth, sess), 0, 0)
		stop := g.cancel
		defer stop()
		// Detect the client going away (we never expect to read from it).
		go func() {
			defer stop()
			defer safego.Recover(safego.Stream)
			for {
				if _, _, err := conn.ReadMessage(); err != nil {
					stop()
					return
				}
			}
		}()

		// Only this goroutine writes to the socket. Nothing of the run is sent once the context has ended.
		send := func(ev provision.Event) bool { return ctx.Err() == nil && writeJSON(conn, ev) == nil }
		defer func() {
			reason := g.Reason()
			if reason == "" {
				return // the client left, or the run ended
			}
			// on record before anything is written to a socket that may not be read
			if audit != nil {
				who := sess.Username
				if who == "" {
					who = sess.OwnerKey()
				}
				detail := map[string]any{
					"job": job.ID, "provider": job.Provider, "remote_addr": r.RemoteAddr, "closed_by": reason,
					"duration_s": int(time.Since(started).Seconds()), auditlog.DetailSubject: sess.OwnerKey(),
				}
				if sess.KubernetesUser != "" {
					detail[auditlog.DetailKubernetesUser] = sess.KubernetesUser
				}
				audit("provision-watch-ended", job.Host, who, detail)
			}
			// -1 is no event of the run: the page shows the line and its place in the log stays as it was
			_ = writeJSON(conn, provision.Event{Seq: -1, Time: time.Now(), Kind: provision.EventLog, Text: "[session closed: " + reason + "]"})
		}()

		for _, ev := range replay {
			if !send(ev) {
				return
			}
		}
		for {
			select {
			case ev, open := <-live:
				if !open || !send(ev) {
					return
				}
			case <-ctx.Done():
				return
			}
		}
	}
}
