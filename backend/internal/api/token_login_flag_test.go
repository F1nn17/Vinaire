package api

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// AUTH_ALLOW_INSECURE_TOKEN_LOGIN is read by the sign-in (authn.Manager.AllowInsecureLogin) and nowhere else: the
// handlers that take a cluster credential, an SSH login or a kubeconfig still refuse plain http from a remote client.
func TestTheTokenLoginSwitchDoesNotUnlockOtherCredentialRoutes(t *testing.T) {
	h := &Handler{} // ProvisionAllowInsecure is the only switch requireSecureTransport reads
	r := httptest.NewRequest(http.MethodPost, "/api/v1/clusters", nil)
	r.RemoteAddr = "192.168.1.20:5000"
	r.Host = "vinaire.k3s.home"
	w := httptest.NewRecorder()
	if h.requireSecureTransport(w, r) || w.Code != http.StatusBadRequest {
		t.Fatalf("plain http from the LAN was accepted for a credential route: %d", w.Code)
	}
}
