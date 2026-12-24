package api

import (
	"context"
	"net/http"
	"time"

	"github.com/gorilla/websocket"
)

// ClusterReadTimeout bounds an ordinary read: a cluster, or a proxy before it, may accept a request and never
// answer (audit VNR-25). It is the API server's own default limit for a request.
const ClusterReadTimeout = 60 * time.Second

// ReadDeadline gives every GET of the API that limit, in one place. It leaves alone what has its own lifetime: a
// WebSocket (live updates, logs, terminals, provisioning output) is ended by its session guard, and a write is not
// cut half-way, where nobody could tell what was done. The port-forward proxy is not under this router group.
func ReadDeadline(limit time.Duration) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet || websocket.IsWebSocketUpgrade(r) {
				next.ServeHTTP(w, r)
				return
			}
			ctx, cancel := context.WithTimeout(r.Context(), limit)
			defer cancel()
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}
