package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/f1nn17/vinaire/backend/internal/provision"
)

func TestHostKeyProbePortAllowlist(t *testing.T) {
	t.Setenv(SSHPortsEnv, "")
	for port, want := range map[int]bool{22: true, 2222: false, 6443: false, 80: false} {
		if sshPortAllowed(port) != want {
			t.Errorf("port %d allowed=%v, want %v", port, !want, want)
		}
	}
	t.Setenv(SSHPortsEnv, "2222, 2200,bogus")
	for port, want := range map[int]bool{22: true, 2222: true, 2200: true, 6443: false} {
		if sshPortAllowed(port) != want {
			t.Errorf("with the list: port %d allowed=%v, want %v", port, !want, want)
		}
	}
}

func TestHostKeyProbeNeedsATLSRequest(t *testing.T) {
	h := &Handler{Provisions: provision.NewRegistry()}
	req := httptest.NewRequest("POST", "http://vinaire.example/api/v1/nodes/provision/hostkey", strings.NewReader(`{"host":"10.0.0.5"}`))
	req.RemoteAddr = "203.0.113.9:4000"
	rec := httptest.NewRecorder()
	h.ProvisionHostKey(rec, req)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "HTTPS") {
		t.Fatalf("plain http probe: %d %s", rec.Code, rec.Body.String())
	}
}
