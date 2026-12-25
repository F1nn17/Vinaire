package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/f1nn17/vinaire/backend/internal/provision"
)

func TestHostKeyProbeNeedsATLSRequest(t *testing.T) {
	h := &Handler{Provisions: provision.NewRegistry()}
	req := httptest.NewRequest("POST", "http://vinaire.example/api/v1/nodes/provision/hostkey", strings.NewReader(`{"host":"10.0.0.5"}`))
	req.RemoteAddr = "203.0.113.9:4000"
	rec := httptest.NewRecorder()
	h.Nodes().ProvisionHostKey(rec, req)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "HTTPS") {
		t.Fatalf("plain http probe: %d %s", rec.Code, rec.Body.String())
	}
}
