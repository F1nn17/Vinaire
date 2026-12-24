package api

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestReadDeadlineBoundsAReadAndLeavesStreamsAndWritesAlone(t *testing.T) {
	var limited bool
	h := ReadDeadline(time.Minute)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, limited = r.Context().Deadline()
	}))
	for _, tc := range []struct {
		name, method string
		upgrade      bool
		want         bool
	}{
		{"a list", http.MethodGet, false, true},
		{"a WebSocket", http.MethodGet, true, false},
		{"a write", http.MethodPost, false, false},
		{"a delete", http.MethodDelete, false, false},
	} {
		r := httptest.NewRequest(tc.method, "/api/v1/pods", nil)
		if tc.upgrade {
			r.Header.Set("Connection", "Upgrade")
			r.Header.Set("Upgrade", "websocket")
		}
		h.ServeHTTP(httptest.NewRecorder(), r)
		if limited != tc.want {
			t.Errorf("%s: deadline = %v, want %v", tc.name, limited, tc.want)
		}
	}
}
