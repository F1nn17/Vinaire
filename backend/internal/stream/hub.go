// Package stream fans out live Kubernetes informer events (added/modified/
// deleted) to connected WebSocket clients. internal/k8s stays a one-shot
// read API; this package is the long-lived-watch counterpart, feeding
// Roadmap Phase 2's "live updates" slice.
package stream

import (
	"log/slog"
	"sync"
	"sync/atomic"
)

// Figures counts what happens to live-update events at each step, over every hub and connection of this process
// (Roadmap Phase 144): the only way to say where an event that never reached a browser went.
type Figures struct {
	Broadcast  uint64 // events the informers handed to a hub
	Queued     uint64 // copies put into a connection's buffer
	Dropped    uint64 // copies that found the buffer full
	Discarded  uint64 // copies taken out of a buffer because the connection was told to reload instead
	Resyncs    uint64 // "reload the list" messages written
	Refused    uint64 // copies the caller's rights (or an unanswered access check) kept back
	Sent       uint64 // copies written to the socket
	SendFailed uint64 // writes that failed, ending the connection
	Clients    int64  // connections subscribed now
}

var figures struct {
	broadcast, queued, dropped, discarded, resyncs, refused, sent, sendFailed atomic.Uint64
	clients                                                                   atomic.Int64
}

// Stats returns the live-update figures since the process started.
func Stats() Figures {
	return Figures{
		Broadcast: figures.broadcast.Load(), Queued: figures.queued.Load(), Dropped: figures.dropped.Load(),
		Discarded: figures.discarded.Load(), Resyncs: figures.resyncs.Load(),
		Refused: figures.refused.Load(), Sent: figures.sent.Load(), SendFailed: figures.sendFailed.Load(),
		Clients: figures.clients.Load(),
	}
}

// Event is one add/modify/delete diff for a single resource, broadcast to
// every connected WebSocket client as JSON. Row's concrete shape depends on
// Kind (rows.WorkloadRow for "pods"/"deployments"/"statefulsets"/
// "daemonsets"/"jobs", rows.NodeRow for "nodes") — kept as `any` rather than
// a shared struct since different resource kinds' rows genuinely have
// different fields (see registerInformer's generic rowOf parameter).
type Event struct {
	// "added" | "modified" | "deleted", or "resync": something could not be delivered, fetch the list again (it
	// carries no Kind and no Row).
	Type string `json:"type"`
	Kind string `json:"kind"` // "pods" | "deployments" | "statefulsets" | "daemonsets" | "jobs" | "nodes"
	Row  any    `json:"row"`
}

// eventBufferSize is how far one connection may fall behind before something is lost for it. A rollout in a large
// cluster produces hundreds of events at once: with the earlier 32 they were lost for every connection that was busy
// for a few milliseconds (Roadmap Phase 144).
const eventBufferSize = 1024

// subscriber is one connection's place in a hub. lost holds a signal when an event could not be delivered to it: the
// connection is then told to fetch its list again (see pump), because a diff that is silently missing leaves a row
// wrong for as long as the page is open.
type subscriber struct {
	events chan Event
	lost   chan struct{}
}

func (s *subscriber) markLost() (first bool) {
	select {
	case s.lost <- struct{}{}:
		return true
	default:
		return false
	}
}

// Hub is a simple in-process pub/sub: informers publish Events, connected
// WebSocket handlers subscribe to receive every Event broadcast afterward.
type Hub struct {
	mu      sync.Mutex
	clients map[*subscriber]struct{}
}

func NewHub() *Hub {
	return &Hub{clients: make(map[*subscriber]struct{})}
}

func (h *Hub) subscribe() *subscriber {
	s := &subscriber{events: make(chan Event, eventBufferSize), lost: make(chan struct{}, 1)}
	h.mu.Lock()
	h.clients[s] = struct{}{}
	h.mu.Unlock()
	figures.clients.Add(1)
	return s
}

func (h *Hub) unsubscribe(s *subscriber) {
	h.mu.Lock()
	delete(h.clients, s)
	h.mu.Unlock()
	figures.clients.Add(-1)
	close(s.events)
}

// Broadcast sends evt to every currently-subscribed client. A client whose
// buffer is full has the event dropped for it rather than blocking the
// informer event loop that all other clients (and cache updates) depend on,
// and is marked so that it is told to fetch the list again.
func (h *Hub) Broadcast(evt Event) {
	h.mu.Lock()
	defer h.mu.Unlock()

	figures.broadcast.Add(1)
	for s := range h.clients {
		select {
		case s.events <- evt:
			figures.queued.Add(1)
		default:
			figures.dropped.Add(1)
			// once per loss, not once per event: under a flood the warnings themselves were a cost
			if s.markLost() {
				slog.Warn("stream: client too slow, events dropped; it will be told to reload", "kind", evt.Kind, "type", evt.Type)
			}
		}
	}
}
