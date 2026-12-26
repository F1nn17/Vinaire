package stream

import (
	"context"
	"errors"
	"github.com/f1nn17/vinaire/backend/internal/originrule"
	"log/slog"
	"net/http"

	"github.com/gorilla/websocket"

	"github.com/f1nn17/vinaire/backend/internal/authn"
	"github.com/f1nn17/vinaire/backend/internal/clusters"
	"github.com/f1nn17/vinaire/backend/internal/safego"
)

// ServeWS upgrades the request to a WebSocket and streams every Event
// broadcast on the selected cluster's hub to this client as JSON, until the
// client disconnects. allowedOrigins mirrors the CORS config (see
// internal/config) — the WebSocket handshake bypasses chi's CORS
// middleware, so origin-checking happens here instead, via the Upgrader.
//
// Unlike a REST call, a WebSocket handshake is still a plain HTTP request,
// so the session cookie (Roadmap Phase 10) rides along automatically —
// no query-param token workaround needed. The target cluster still comes
// from `?cluster=` (Roadmap Phase 11), since that isn't something a cookie
// can carry.
//
// This Hub's informers watch with the backend's own credentials, so what they
// see is the whole cluster. Each event is therefore checked, as the connected
// user, against the cluster's RBAC before it is sent (see authz.go): a
// namespace the user's own token can't list never surfaces here either.
// authn.ModeDisabled has no user identity and skips the check.
func ServeWS(hubs *HubRegistry, registry *clusters.Registry, defaultCluster string, origins originrule.Rule, auth *authn.Manager) http.HandlerFunc {
	upgrader := websocket.Upgrader{CheckOrigin: originChecker(origins)}

	return func(w http.ResponseWriter, r *http.Request) {
		sess, ok := auth.Authenticate(r)
		if !ok {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		clusterName := r.URL.Query().Get("cluster")
		if clusterName == "" {
			clusterName = defaultCluster
		}
		var authorizer *eventAuthorizer
		var openedEntry *clusters.Entry // the entry this stream is bound to (streamCheck)
		if auth.Mode != authn.ModeDisabled {
			cs, entry, err := clientsetAndEntryFor(registry, auth, sess, clusterName)
			if errors.Is(err, authn.ErrWrongCluster) {
				http.Error(w, "this session is signed in to another cluster", http.StatusForbidden)
				return
			}
			if err != nil {
				http.Error(w, "unknown cluster", http.StatusBadRequest)
				return
			}
			authorizer = newEventAuthorizer(ssarCheck(cs))
			openedEntry = entry
		} else if entry, ok := registry.Resolve(clusterName); ok {
			openedEntry = entry
		}
		hub, ok := hubs.Get(clusterName)
		if !ok {
			http.Error(w, "unknown cluster", http.StatusBadRequest)
			return
		}

		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			slog.Error("stream: websocket upgrade failed", "error", err)
			return
		}
		defer conn.Close()

		client := hub.subscribe()
		defer hub.unsubscribe(client)

		// the stream ends with the session (sign-out, revoke, expiry), not only with the client
		ctx, g := newGuardReason(r.Context(), streamCheck(auth, sess, registry, clusterName, openedEntry), 0, 0)
		defer g.cancel()

		// gorilla/websocket requires an active reader to process control
		// frames (ping/pong/close) and to notice the peer disconnecting;
		// this connection is otherwise server-push-only, so incoming
		// messages are read and discarded.
		clientGone := make(chan struct{})
		go func() {
			defer close(clientGone)
			defer safego.Recover(safego.Stream)
			for {
				if _, _, err := conn.ReadMessage(); err != nil {
					return
				}
			}
		}()

		var allow func(context.Context, Event) bool
		if authorizer != nil {
			// an event held back because the cluster could not be asked is lost for this person just like a dropped one
			authorizer.unanswered = func() { client.markLost() }
			allow = authorizer.allow
		}
		pump(ctx, client, clientGone, resyncMinInterval, allow, func(e Event) error { return writeJSON(conn, e) })
	}
}
