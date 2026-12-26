package machine

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/f1nn17/vinaire/backend/internal/provision"
)

const fingerprint = "SHA256:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"

func TestAMachineIsAcceptedOnlyWithAConfirmedHostKeyAndALogin(t *testing.T) {
	ok := SSHTarget{Host: "192.0.2.10", Username: "root", HostKeyFingerprint: fingerprint, Auth: SSHAuth{Type: "password", Password: "pw"}}
	got, err := ok.ToTarget("node")
	if err != nil || got.Port != 22 || got.HostKeyFingerprint != fingerprint {
		t.Fatalf("%+v %v", got, err)
	}
	key := ok
	key.Auth = SSHAuth{Type: "key", PrivateKey: "k"}
	if _, err := key.ToTarget("node"); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*SSHTarget){
		"no user":        func(s *SSHTarget) { s.Username = "" },
		"no fingerprint": func(s *SSHTarget) { s.HostKeyFingerprint = "" },
		"no password":    func(s *SSHTarget) { s.Auth.Password = "" },
		"no key":         func(s *SSHTarget) { s.Auth = SSHAuth{Type: "key"} },
		"no auth type":   func(s *SSHTarget) { s.Auth.Type = "" },
		"loopback":       func(s *SSHTarget) { s.Host = "127.0.0.1" },
	} {
		bad := ok
		change(&bad)
		if _, err := bad.ToTarget("node"); err == nil || !strings.HasPrefix(err.Error(), "node: ") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestOnlyWhoMayCreateNodesMayGrowACluster(t *testing.T) {
	for name, c := range map[string]struct {
		status  int
		allowed bool
		want    int
	}{
		"allowed":          {http.StatusCreated, true, http.StatusOK},
		"not allowed":      {http.StatusCreated, false, http.StatusForbidden},
		"the check failed": {http.StatusForbidden, false, http.StatusForbidden},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(c.status)
			if c.status != http.StatusCreated {
				_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"Forbidden","code":403}`))
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"kind": "SelfSubjectAccessReview", "apiVersion": "authorization.k8s.io/v1", "status": map[string]any{"allowed": c.allowed}})
		}))
		cfg := &rest.Config{Host: srv.URL}
		cfg.ContentType = "application/json"
		w := httptest.NewRecorder()
		if got := RequireNodeCreate(context.Background(), w, kubernetes.NewForConfigOrDie(cfg)); got != c.allowed || w.Code != c.want {
			t.Errorf("%s: %v %d %s", name, got, w.Code, w.Body)
		}
		srv.Close()
	}
}

func TestProvisioningWithoutARegistryIsOff(t *testing.T) {
	w := httptest.NewRecorder()
	if ProvisioningEnabled(w, nil) || w.Code != http.StatusServiceUnavailable {
		t.Errorf("%d", w.Code)
	}
	if !ProvisioningEnabled(httptest.NewRecorder(), provision.NewRegistry()) {
		t.Error("a registry turns it on")
	}
}

func TestKubeadmOptionsAreCheckedAgainstTheConfiguration(t *testing.T) {
	if _, err := (KubeadmRequest{Minor: "0.1"}).Options(); err == nil {
		t.Error("an unknown version must be refused")
	}
	if _, err := (KubeadmRequest{}).Options(); err != nil {
		t.Error(err)
	}
}
