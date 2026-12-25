package safego

import (
	"bufio"
	"io"
	"net"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
)

// Recoverer is the router's recovery of a panic in a request's own goroutine. It replaces chi's middleware.Recoverer,
// which printed the panic value to stderr. It logs what Report logs plus the request id and the matched route pattern,
// never the URL, the query, a header or the body.
//
// A client that has been sent nothing gets 500. A response already started, or a connection a handler took over
// (WebSocket), is not written to again. http.ErrAbortHandler is raised again: it is how a handler asks net/http to
// drop the connection.
func Recoverer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		state := &tracked{WrapResponseWriter: middleware.NewWrapResponseWriter(w, r.ProtoMajor)}
		defer func() {
			v := recover()
			if v == nil {
				return
			}
			// compared by identity, as net/http does: a wrapped one would be printed there with its text
			if v == http.ErrAbortHandler {
				panic(v)
			}
			route := ""
			if rc := chi.RouteContext(r.Context()); rc != nil {
				route = rc.RoutePattern()
			}
			_ = report(Request, v, "request_id", middleware.GetReqID(r.Context()), "route", route)
			if state.hijacked || state.Status() != 0 {
				return
			}
			h := w.Header()
			// what the handler said about the answer it did not give
			h.Del("Content-Length")
			h.Del("Content-Encoding")
			h.Del("Content-Disposition")
			h.Set("Content-Type", "application/json")
			h.Set("X-Content-Type-Options", "nosniff")
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, `{"error":"`+ErrPanicked.Error()+`"}`+"\n")
		}()
		next.ServeHTTP(state.writer(), r)
	})
}

// tracked remembers whether the handler took the connection over; chi's wrapper remembers what was written.
type tracked struct {
	middleware.WrapResponseWriter
	hijacked bool
}

// writer offers the handler the same optional interfaces the server's writer has.
func (t *tracked) writer() http.ResponseWriter {
	f, canFlush := t.WrapResponseWriter.(http.Flusher)
	h, canHijack := t.WrapResponseWriter.(http.Hijacker)
	rf, canReadFrom := t.WrapResponseWriter.(io.ReaderFrom)
	switch {
	case canFlush && canHijack && canReadFrom: // HTTP/1.1
		return struct {
			*tracked
			http.Flusher
			http.Hijacker
			io.ReaderFrom
		}{t, f, hijacker{h, t}, rf}
	case canHijack:
		// a writer that hijacks without the other two does not come from net/http; it loses them here
		return struct {
			*tracked
			http.Hijacker
		}{t, hijacker{h, t}}
	case canFlush: // HTTP/2
		return struct {
			*tracked
			http.Flusher
		}{t, f}
	}
	return t
}

type hijacker struct {
	under http.Hijacker
	state *tracked
}

func (h hijacker) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	conn, rw, err := h.under.Hijack()
	if err == nil {
		h.state.hijacked = true
	}
	return conn, rw, err
}
