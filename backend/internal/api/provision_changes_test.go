package api

// Provisioning and the node terminal's host-key probe reach out to machines: who may not create nodes is refused before
// anything is read or connected to, what fails validation starts no run, and a run that starts is on record without its
// secrets. The Marketplace's handlers, which need a chart repository for a success, are held here to their refusals of
// bad input.

import (
	"net/http"
	"strings"
	"testing"

	"github.com/f1nn17/vinaire/backend/internal/helm"
	"github.com/f1nn17/vinaire/backend/internal/provision"
)

const sshNode = `{"host":"192.0.2.10","port":22,"username":"root","auth":{"type":"password","password":"SSH-PASSWORD-VALUE"},"hostKeyFingerprint":"SHA256:47DEQpj8HBSa+/TImW+5JCeuQeRkm5NMpJWZG3hSuFU"}`

func provisionHarness(t *testing.T) *harness {
	t.Helper()
	hs := changeHarness(t, nil)
	hs.h.Provisions = provision.NewRegistry()
	hs.h.ProvisionAllowInsecure, hs.h.NodeTerminalEnabled = true, true
	hs.h.ClusterStore = &memClusterStore{}
	return hs
}

func provisionHandlers(h *Handler) map[string]http.HandlerFunc {
	return map[string]http.HandlerFunc{
		"host key":          h.Nodes().ProvisionHostKey,
		"terminal host key": h.Nodes().NodeTerminalHostKey,
		"import over SSH":   h.ClusterAdmin().ClusterSSHStart(provision.ModeImport),
		"create over SSH":   h.ClusterAdmin().ClusterSSHStart(provision.ModeCreate),
		"add a node":        h.Nodes().ProvisionStart,
		"reset a server":    h.Nodes().ProvisionReset,
	}
}

func TestProvisioningIsRefusedToWhoMayNotCreateNodes(t *testing.T) {
	hs := provisionHarness(t)
	// every right on Vinaire's own settings, none on nodes
	hs.api.grant("viewer", allVinaireRights...)
	for name, h := range provisionHandlers(hs.h) {
		if w := hs.act(h, nil, `{}`); w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "create nodes") {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	if r := hs.records(t); len(r) != 0 {
		t.Errorf("a refused run is on record as started: %+v", r)
	}
}

func TestInvalidProvisioningStartsNothing(t *testing.T) {
	hs := provisionHarness(t)
	hs.api.grant("viewer", append([]string{"/nodes/create"}, allVinaireRights...)...)
	for name, c := range map[string]struct {
		h    http.HandlerFunc
		body string
	}{
		"host key, not JSON":          {hs.h.Nodes().ProvisionHostKey, `{`},
		"host key, another port":      {hs.h.Nodes().ProvisionHostKey, `{"host":"10.0.0.1","port":6379}`},
		"terminal key, not a node":    {hs.h.Nodes().NodeTerminalHostKey, `{"host":"10.9.9.9"}`},
		"import, unknown field":       {hs.h.ClusterAdmin().ClusterSSHStart(provision.ModeImport), `{"shell":"x"}`},
		"import, unknown provider":    {hs.h.ClusterAdmin().ClusterSSHStart(provision.ModeImport), `{"provider":"rke","node":` + sshNode + `,"name":"n"}`},
		"create, a name with a slash": {hs.h.ClusterAdmin().ClusterSSHStart(provision.ModeCreate), `{"provider":"k3s","node":` + sshNode + `,"name":"a/b"}`},
		"add a node, no fingerprint":  {hs.h.Nodes().ProvisionStart, `{"provider":"k3s","node":{"host":"192.0.2.10","username":"root","auth":{"type":"password","password":"p"}}}`},
		"add a node, no token":        {hs.h.Nodes().ProvisionStart, `{"provider":"k3s","node":` + sshNode + `}`},
		"reset, not confirmed":        {hs.h.Nodes().ProvisionReset, `{"provider":"k3s","node":` + sshNode + `,"confirmHost":"other"}`},
		"reset, unknown provider":     {hs.h.Nodes().ProvisionReset, `{"provider":"rke","node":` + sshNode + `,"confirmHost":"192.0.2.10"}`},
	} {
		if w := hs.act(c.h, nil, c.body); w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	if r := hs.records(t); len(r) != 0 {
		t.Errorf("an invalid run is on record: %+v", r)
	}
}

func TestAStartedRunIsOnRecordWithoutItsSecrets(t *testing.T) {
	for action, body := range map[string]string{
		"provision-reset": `{"provider":"k3s","node":` + sshNode + `,"confirmHost":"192.0.2.10"}`,
	} {
		hs := provisionHarness(t)
		hs.api.grant("viewer", "/nodes/create")
		w := hs.act(hs.h.Nodes().ProvisionReset, nil, body)
		if w.Code != http.StatusAccepted {
			t.Fatalf("%s: %d %s", action, w.Code, w.Body)
		}
		hs.assertRecorded(t, action, "192.0.2.10")
		for _, e := range hs.records(t) {
			for k, v := range e.Detail {
				if s, ok := v.(string); ok && strings.Contains(s, "SSH-PASSWORD-VALUE") {
					t.Errorf("%s carries the password in %q", e.Action, k)
				}
			}
		}
	}
}

func TestTheMarketplaceRefusesInvalidRequests(t *testing.T) {
	hs := changeHarness(t, nil)
	hs.h.InstallJobs = helm.NewJobs()
	params := map[string]string{"namespace": "app", "name": "web", "id": "nobody"}
	for name, h := range map[string]http.HandlerFunc{
		"install": hs.h.Marketplace().CatalogInstall, "upgrade": hs.h.Marketplace().CatalogUpgrade, "preflight": hs.h.Marketplace().CatalogInstallPreflight,
		"manifest": hs.h.Marketplace().CatalogInstallManifest, "install job": hs.h.Marketplace().CatalogStartInstallJob,
	} {
		for _, body := range []string{`{`, `{"postRenderer":"sh"}`} {
			if w := hs.act(h, params, body); w.Code != http.StatusBadRequest {
				t.Errorf("%s %s: %d %s", name, body, w.Code, w.Body)
			}
		}
	}
	if w := hs.act(hs.h.Marketplace().CatalogCancelInstallJob, params, ""); w.Code != http.StatusNotFound {
		t.Errorf("cancelling an install nobody started: %d", w.Code)
	}
	if got := hs.changed(); len(got) != 0 {
		t.Errorf("the cluster was changed: %v", got)
	}
	if r := hs.records(t); len(r) != 0 {
		t.Errorf("on record: %+v", r)
	}
}
