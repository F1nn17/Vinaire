package stream

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/f1nn17/vinaire/backend/internal/originrule"
	"io"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/gorilla/websocket"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/remotecommand"

	auditlog "github.com/f1nn17/vinaire/backend/internal/audit"
	"github.com/f1nn17/vinaire/backend/internal/authn"
	"github.com/f1nn17/vinaire/backend/internal/clusters"
	"github.com/f1nn17/vinaire/backend/internal/kubeclient"
	"github.com/f1nn17/vinaire/backend/internal/safego"
)

// shell is the command exec'd into the container. Distroless/scratch images
// have no shell at all — that's a real failure mode (see risk notes in
// ROADMAP.md), surfaced to the client as a session-ended message rather
// than a silently hung connection.
var shell = []string{"/bin/sh"}

// execControlMessage is what the frontend sends over the exec WebSocket —
// either a chunk of typed input or a terminal resize. Server-to-client
// messages are raw PTY output bytes, not JSON (xterm.js just wants to
// `write()` them directly).
type execControlMessage struct {
	Type string `json:"type"` // "stdin" | "resize"
	Data string `json:"data,omitempty"`
	Cols uint16 `json:"cols,omitempty"`
	Rows uint16 `json:"rows,omitempty"`
}

// ServeExec upgrades to a WebSocket and bridges it to a TTY exec session
// inside a container (the `kubectl exec -it ... -- /bin/sh` equivalent),
// using client-go's SPDY executor against the pod's exec subresource. Route
// params: {namespace}/{name}; optional `?container=` and `?cluster=`
// (Roadmap Phase 11) query params. The session cookie (Roadmap Phase 10)
// rides along on the WebSocket handshake automatically. Whether the caller
// is actually allowed to exec into this pod is decided by the real
// Kubernetes RBAC bound to their own logged-in identity — an unauthorized
// attempt fails with a real error from the exec subresource call itself,
// same as `kubectl exec` would; Vinaire doesn't evaluate that separately.
//
// Opening a terminal in a container is one of the most powerful things Vinaire
// does, so the start and the end of every session are audited (who, which pod and
// container, from where, for how long) — Roadmap Phase 36.
func ServeExec(registry *clusters.Registry, auth *authn.Manager, origins originrule.Rule, audit AuditFunc) http.HandlerFunc {
	upgrader := websocket.Upgrader{CheckOrigin: originChecker(origins)}
	idleLimit, maxLifetime := execLimits()

	return func(w http.ResponseWriter, r *http.Request) {
		sess, ok := auth.Authenticate(r)
		if !ok {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		namespace := chi.URLParam(r, "namespace")
		openedEntry, restConfig, err := restConfigFor(registry, auth, sess, r.URL.Query().Get("cluster"))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		clientset, err := kubernetes.NewForConfig(restConfig)
		if err != nil {
			http.Error(w, "failed to build kubernetes client: "+err.Error(), http.StatusInternalServerError)
			return
		}

		name := chi.URLParam(r, "name")
		container := resolveContainer(r.Context(), clientset, namespace, name, r.URL.Query().Get("container"))

		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			slog.Error("exec: websocket upgrade failed", "error", err)
			return
		}
		defer conn.Close()

		who := sess.Username
		if who == "" {
			who = sess.OwnerKey()
		}
		started := time.Now()
		var g *guard // set once the session runs; the end-of-session audit reads why it was closed
		guardReason := func() string {
			if g == nil {
				return ""
			}
			return g.Reason()
		}
		// the stable identity next to the display name (Roadmap Phase 118, audit VNR-14); AuditBackground lifts these out of the detail
		stable := func(m map[string]any) map[string]any {
			m[auditlog.DetailSubject] = sess.OwnerKey()
			if sess.KubernetesUser != "" {
				m[auditlog.DetailKubernetesUser] = sess.KubernetesUser
			}
			return m
		}
		detail := stable(map[string]any{
			"namespace": namespace, "container": container, "cluster": r.URL.Query().Get("cluster"), "remote_addr": r.RemoteAddr,
		})
		if audit != nil {
			audit("exec", name, who, detail)
			defer func() {
				ended := stable(map[string]any{"namespace": namespace, "container": container, "duration_s": int(time.Since(started).Seconds())})
				if reason := guardReason(); reason != "" {
					ended["closed_by"] = reason
				}
				audit("exec-ended", name, who, ended)
			}()
		}

		req := clientset.CoreV1().RESTClient().Post().
			Resource("pods").
			Namespace(namespace).
			Name(name).
			SubResource("exec").
			VersionedParams(&corev1.PodExecOptions{
				Container: container,
				Command:   shell,
				Stdin:     true,
				Stdout:    true,
				Stderr:    true,
				TTY:       true,
			}, scheme.ParameterCodec)

		executor, err := kubeclient.NewSPDYExecutor(restConfig, http.MethodPost, req.URL())
		if err != nil {
			_ = conn.SetWriteDeadline(time.Now().Add(wsWriteTimeout))
			_ = conn.WriteMessage(websocket.TextMessage, []byte("exec setup failed: "+err.Error()+"\r\n"))
			return
		}

		// the terminal ends with the client, with the session (sign-out, revoke, expiry), when the right to exec is taken
		// away, after idleLimit without input and after maxLifetime in all
		var ctx context.Context
		// the executor POSTs, which the API server authorizes as "create" on pods/exec
		ctx, g = newStreamGuard(r.Context(), auth, sess, registry, r.URL.Query().Get("cluster"), openedEntry, idleLimit, maxLifetime,
			podRight("create", "exec", namespace, name))
		cancel := g.cancel
		defer cancel()

		stdin := &wsStdin{ctx: ctx, msgs: make(chan []byte, 16)}
		sizeQueue := &wsTerminalSizeQueue{sizes: make(chan remotecommand.TerminalSize, 4)}

		// readClientMessages cancels ctx on its way out, a panic included
		safego.Go(safego.Stream, func() {
			readClientMessages(ctx, cancel, conn, stdin.msgs, sizeQueue.sizes, g.Touch)
		})

		out := &wsWriter{conn: conn}
		err = untilDone(ctx, func() error {
			return executor.StreamWithContext(ctx, remotecommand.StreamOptions{
				Stdin:             stdin,
				Stdout:            out,
				Stderr:            out,
				Tty:               true,
				TerminalSizeQueue: sizeQueue,
			})
		})
		if reason := g.Reason(); reason != "" {
			_ = out.writeLast("\r\n[session closed: " + reason + "]\r\n")
		} else if err != nil && ctx.Err() == nil {
			slog.Warn("exec: session ended", "namespace", namespace, "name", name, "container", container, "error", err)
			_ = out.writeLast("\r\n[session ended: " + err.Error() + "]\r\n")
		}
	}
}

// untilDone runs stream and returns when it does, or as soon as ctx ends. client-go's SPDY upgrade does not look at
// ctx while it waits for the API server's answer: without this a terminal whose session ended stayed open, with
// nothing said and no end record, until the cluster answered. A stream that is left behind still has the ended ctx
// (it closes its connection as soon as it has one, and wsStdin gives it nothing), and writeLast keeps it off the socket.
func untilDone(ctx context.Context, stream func() error) error {
	result := make(chan error, 1)
	safego.Go(safego.Stream, func() {
		err := safego.ErrPanicked // what is left when stream panics
		defer func() { result <- err }()
		err = stream()
	})
	select {
	case err := <-result:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// readClientMessages decodes stdin/resize control messages from the client
// until it disconnects, then cancels ctx so the exec session tears down
// promptly instead of hanging on a dead connection.
func readClientMessages(ctx context.Context, cancel context.CancelFunc, conn *websocket.Conn, stdin chan<- []byte, sizes chan<- remotecommand.TerminalSize, touch func()) {
	defer cancel()
	defer close(stdin)
	defer close(sizes)

	for {
		_, data, err := conn.ReadMessage()
		if err != nil {
			return
		}

		var msg execControlMessage
		if err := json.Unmarshal(data, &msg); err != nil {
			continue
		}

		switch msg.Type {
		case "stdin":
			touch()
			select {
			case stdin <- []byte(msg.Data):
			case <-ctx.Done():
				return
			}
		case "resize":
			select {
			case sizes <- remotecommand.TerminalSize{Width: msg.Cols, Height: msg.Rows}:
			case <-ctx.Done():
				return
			}
		}
	}
}

// wsStdin adapts a channel of client-typed byte chunks into the io.Reader
// remotecommand.StreamOptions.Stdin expects, buffering any part of a chunk
// that doesn't fit the caller's read buffer in one call.
type wsStdin struct {
	ctx     context.Context
	msgs    chan []byte
	pending []byte
}

func (s *wsStdin) Read(p []byte) (int, error) {
	if s.ctx.Err() != nil {
		return 0, io.EOF // nothing typed reaches the pod once the session is over
	}
	if len(s.pending) == 0 {
		select {
		case data, ok := <-s.msgs:
			if !ok {
				return 0, io.EOF
			}
			s.pending = data
		case <-s.ctx.Done():
			return 0, io.EOF
		}
	}

	n := copy(p, s.pending)
	s.pending = s.pending[n:]
	return n, nil
}

// wsWriter adapts a WebSocket connection into the io.Writer
// remotecommand.StreamOptions.Stdout/Stderr expect. Both stdout and stderr
// share one instance here (and thus one mutex) since only one goroutine may
// write to a gorilla/websocket connection at a time.
type wsWriter struct {
	conn *websocket.Conn
	mu   sync.Mutex
	done bool // writeLast has been called: nothing follows the closing words
}

func (w *wsWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.write(p)
}

// write is Write for a caller that holds mu.
func (w *wsWriter) write(p []byte) (int, error) {
	if w.done {
		return 0, errWriterDone
	}
	_ = w.conn.SetWriteDeadline(time.Now().Add(wsWriteTimeout))
	if err := w.conn.WriteMessage(websocket.TextMessage, p); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (w *wsWriter) writeText(s string) error {
	_, err := w.Write([]byte(s))
	return err
}

var errWriterDone = errors.New("the terminal is closed")

// writeLast writes the closing words; output that arrives afterwards is refused.
func (w *wsWriter) writeLast(s string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	_, err := w.write([]byte(s))
	w.done = true
	return err
}

// wsWriteTimeout bounds one message to the browser. A browser that stops reading would otherwise block the
// writer for ever, and with it whatever is waiting to close the stream (audit VNR-21).
const wsWriteTimeout = 10 * time.Second

// writeJSON is conn.WriteJSON with that bound. Only for a connection with a single writer.
func writeJSON(conn *websocket.Conn, v any) error {
	_ = conn.SetWriteDeadline(time.Now().Add(wsWriteTimeout))
	return conn.WriteJSON(v)
}

// wsTerminalSizeQueue adapts client resize messages into the
// remotecommand.TerminalSizeQueue the SPDY executor polls for PTY resizes
// (called once immediately for the initial size, then again per resize).
type wsTerminalSizeQueue struct {
	sizes chan remotecommand.TerminalSize
}

func (q *wsTerminalSizeQueue) Next() *remotecommand.TerminalSize {
	size, ok := <-q.sizes
	if !ok {
		return nil
	}
	return &size
}
