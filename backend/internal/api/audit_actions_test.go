package api

// The audit record of the actions Roadmap Phase 149 listed as untested: GitOps sources, catalog install and upgrade,
// a cluster made over SSH or added from a kubeconfig, Keycloak's sign-in theme, port-forward and a Deployment rollback.
// Each success is held to who (display name, stable identity, the account the cluster sees), what, which object, and
// that no secret is in the record.

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"helm.sh/helm/v3/pkg/chart"
	"helm.sh/helm/v3/pkg/chartutil"
	"k8s.io/apimachinery/pkg/util/httpstream"
	"k8s.io/apimachinery/pkg/util/httpstream/spdy"

	"github.com/f1nn17/vinaire/backend/internal/audit"
	"github.com/f1nn17/vinaire/backend/internal/authn"
	"github.com/f1nn17/vinaire/backend/internal/gitops"
	"github.com/f1nn17/vinaire/backend/internal/helm"
	"github.com/f1nn17/vinaire/backend/internal/provision"
)

const (
	actorName     = "Ann Example"
	actorKubeUser = "oidc:ann"
)

// signIn replaces the "viewer" session with a person who has all three names, and returns their stable identity.
func (hs *harness) signIn(t *testing.T) string {
	t.Helper()
	sess := &authn.Session{ID: "sess-viewer", K8sToken: "viewer", Username: actorName, KubernetesUser: actorKubeUser,
		Issuer: "https://idp.example", Subject: "sub-ann", ExpiresAt: time.Now().Add(time.Hour)}
	hs.mgr.Sessions.Delete(sess.ID)
	if err := hs.mgr.Sessions.Create(sess); err != nil {
		t.Fatal(err)
	}
	return sess.OwnerKey()
}

// recorded waits for the record of action — some are written by a background job — and fails unless it names the
// object, says who did it in all three ways, and carries none of the secrets.
func (hs *harness) recorded(t *testing.T, subject, action, namespace, name string, secrets ...string) audit.Entry {
	t.Helper()
	var all []audit.Entry
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		res, err := hs.h.Audit.Query(audit.Filter{}, 50)
		if err != nil {
			t.Fatal(err)
		}
		all = res.Entries
		for _, e := range all {
			if e.Action != action {
				continue
			}
			if e.Name != name || e.Namespace != namespace {
				t.Errorf("%s names %q/%q, want %q/%q", action, e.Namespace, e.Name, namespace, name)
			}
			if e.Identity != actorName || e.Subject != subject || e.KubernetesUser != actorKubeUser {
				t.Errorf("%s does not say who: identity %q, subject %q, kubernetes user %q", action, e.Identity, e.Subject, e.KubernetesUser)
			}
			raw, _ := json.Marshal(all)
			for _, s := range secrets {
				if strings.Contains(string(raw), s) || strings.Contains(string(raw), base64.StdEncoding.EncodeToString([]byte(s))) {
					t.Errorf("the audit log carries the secret %q: %s", s, raw)
				}
			}
			return e
		}
	}
	t.Fatalf("no %q record in %+v", action, all)
	return audit.Entry{}
}

// ---- a cluster that keeps what it is given ----------------------------------------

// keepingCluster is enough of an API server for Helm and for a GitOps apply: ConfigMaps and Secrets are kept.
func keepingCluster() func(http.ResponseWriter, *http.Request) bool {
	var mu sync.Mutex
	objects := map[string][]byte{}
	return func(w http.ResponseWriter, r *http.Request) bool {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		reply := func(v any) bool { _ = json.NewEncoder(w).Encode(v); return true }
		parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		switch r.URL.Path {
		case "/openapi/v2": // Helm validates a manifest against this: an empty (protobuf) document allows it all
			w.Header().Set("Content-Type", "application/octet-stream")
			return true
		case "/version":
			return reply(map[string]any{"major": "1", "minor": "35", "gitVersion": "v1.35.0"})
		case "/api":
			return reply(map[string]any{"kind": "APIVersions", "versions": []string{"v1"}})
		case "/apis":
			return reply(map[string]any{"kind": "APIGroupList", "groups": []any{}})
		case "/api/v1":
			verbs := []string{"get", "list", "create", "update", "patch", "delete"}
			return reply(map[string]any{"kind": "APIResourceList", "groupVersion": "v1", "resources": []any{
				map[string]any{"name": "configmaps", "kind": "ConfigMap", "namespaced": true, "verbs": verbs},
				map[string]any{"name": "secrets", "kind": "Secret", "namespaced": true, "verbs": verbs}}})
		}
		// /api/v1/namespaces/{ns}/{configmaps|secrets}[/{name}]
		if len(parts) < 5 || parts[2] != "namespaces" || (parts[4] != "configmaps" && parts[4] != "secrets") {
			return false
		}
		body, _ := io.ReadAll(r.Body)
		switch {
		case r.Method == http.MethodPost:
			var o struct {
				Metadata struct{ Name string } `json:"metadata"`
			}
			_ = json.Unmarshal(body, &o)
			objects[r.URL.Path+"/"+o.Metadata.Name] = body
			_, _ = w.Write(body)
		case r.Method == http.MethodPut || r.Method == http.MethodPatch:
			if r.Method == http.MethodPut || objects[r.URL.Path] == nil {
				objects[r.URL.Path] = body
			}
			_, _ = w.Write(objects[r.URL.Path])
		case len(parts) == 6 && objects[r.URL.Path] != nil:
			_, _ = w.Write(objects[r.URL.Path])
		case len(parts) == 6:
			w.WriteHeader(http.StatusNotFound)
			return reply(map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": "NotFound", "code": 404})
		default:
			items := []json.RawMessage{}
			for path, o := range objects {
				if strings.HasPrefix(path, r.URL.Path+"/") {
					items = append(items, o)
				}
			}
			kind := "ConfigMapList"
			if parts[4] == "secrets" {
				kind = "SecretList"
			}
			return reply(map[string]any{"kind": kind, "apiVersion": "v1", "items": items})
		}
		return true
	}
}

// ---- GitOps sources ----------------------------------------------------------------

type fakeFetcher struct{}

func (fakeFetcher) Check(context.Context, gitops.Source) error { return nil }
func (fakeFetcher) Fetch(context.Context, gitops.Source) (*gitops.Snapshot, error) {
	return &gitops.Snapshot{Commit: "0123456789abcdef", Files: map[string][]byte{
		"cm.yaml": []byte("apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: cfg\ndata:\n  a: b\n")}}, nil
}

func TestAGitOpsSourceIsOnRecordWhenAddedSyncedAndRemoved(t *testing.T) {
	hs := changeHarness(t, nil)
	subject := hs.signIn(t)
	hs.api.handle = keepingCluster()
	hs.api.grant("viewer", allVinaireRights...)
	hs.h.ProvisionAllowInsecure = true
	m := gitops.NewManager(newFakeDocs(true), hs.h.Clusters, fakeFetcher{}, hs.h.AuditBackground)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	if err := m.Start(ctx); err != nil {
		t.Fatal(err)
	}
	hs.h.GitOps = m
	if w := hs.act(hs.h.GitOpsSetMode, nil, `{"mode":"native"}`); w.Code != http.StatusOK {
		t.Fatalf("mode: %d %s", w.Code, w.Body)
	}
	secrets := []string{"GIT-TOKEN-SECRET", "APPLY-TOKEN-SECRET"}
	w := hs.act(hs.h.GitOpsAddSource, nil, `{"name":"shop","repoURL":"https://git.example.com/shop.git","namespace":"app",`+
		`"gitToken":"GIT-TOKEN-SECRET","applyToken":"APPLY-TOKEN-SECRET"}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("add: %d %s", w.Code, w.Body)
	}
	var v gitops.SourceView
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	e := hs.recorded(t, subject, "gitops-source-create", "", "shop", secrets...)
	if e.Detail["repo"] != "https://git.example.com/shop.git" || e.Detail["cluster"] != "home" {
		t.Errorf("detail: %+v", e.Detail)
	}

	params := map[string]string{"id": v.ID}
	if w := hs.act(hs.h.GitOpsSyncSource, params, ""); w.Code != http.StatusAccepted {
		t.Fatalf("sync: %d %s", w.Code, w.Body)
	}
	hs.recorded(t, subject, "gitops-sync-now", "", "shop", secrets...)
	// what the click applied is recorded by the background worker, and names the same person
	e = hs.recorded(t, subject, "gitops-apply", "", "shop", secrets...)
	if e.Detail["manual"] != true || e.Detail["applied"] != float64(1) || e.Detail[audit.DetailSubject] != nil {
		t.Errorf("detail: %+v", e.Detail)
	}

	if w := hs.act(hs.h.GitOpsRemoveSource, params, ""); w.Code != http.StatusOK {
		t.Fatalf("remove: %d %s", w.Code, w.Body)
	}
	hs.recorded(t, subject, "gitops-source-delete", "", "shop", secrets...)
}

// ---- catalog install and upgrade ---------------------------------------------------

func demoRepo(t *testing.T) *helm.Catalog {
	t.Helper()
	version := func(v string) []byte {
		p, err := chartutil.Save(&chart.Chart{
			Metadata: &chart.Metadata{APIVersion: "v2", Name: "demo", Version: v, Type: "application"},
			Templates: []*chart.File{{Name: "templates/cm.yaml",
				Data: []byte("apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: {{ .Release.Name }}\ndata:\n  v: " + v + "\n")}},
		}, t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	charts := map[string][]byte{}
	index := "apiVersion: v1\nentries:\n  demo:\n"
	for _, v := range []string{"1.1.0", "1.0.0"} {
		data := version(v)
		sum := sha256.Sum256(data)
		charts["/demo-"+v+".tgz"] = data
		index += fmt.Sprintf("    - name: demo\n      version: %s\n      digest: %q\n      urls: [demo-%s.tgz]\n", v, hex.EncodeToString(sum[:]), v)
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/index.yaml" {
			_, _ = io.WriteString(w, index)
			return
		}
		_, _ = w.Write(charts[r.URL.Path])
	}))
	t.Cleanup(srv.Close)
	return helm.NewCatalogWithClient(helm.Config{Repos: []helm.Repo{{Name: "fake", URL: srv.URL}}}, srv.Client())
}

func catalogHarness(t *testing.T) (*harness, string) {
	t.Helper()
	hs := changeHarness(t, nil)
	subject := hs.signIn(t)
	hs.api.handle = keepingCluster()
	hs.api.grant("viewer", "/secrets/get", "/secrets/list", "/secrets/create", "/configmaps/get", "/configmaps/list", "/configmaps/create")
	cat := demoRepo(t)
	hs.h.Catalog, hs.h.Releases, hs.h.InstallJobs = cat, &helm.Releases{Catalog: cat}, helm.NewJobs()
	return hs, subject
}

const installDemo = `{"repo":"fake","chart":"demo","version":"1.0.0","namespace":"app","release":"web","values":"password: HELM-VALUE-SECRET"}`

func TestACatalogInstallAndUpgradeAreOnRecordWithoutTheValues(t *testing.T) {
	hs, subject := catalogHarness(t)
	if w := hs.act(hs.h.Marketplace().CatalogInstall, nil, installDemo); w.Code != http.StatusCreated {
		t.Fatalf("install: %d %s", w.Code, w.Body)
	}
	e := hs.recorded(t, subject, "helm-install", "app", "web", "HELM-VALUE-SECRET")
	if e.Detail["chart"] != "demo" || e.Detail["repo"] != "fake" || e.Detail["version"] != "1.0.0" {
		t.Errorf("detail: %+v", e.Detail)
	}
	w := hs.act(hs.h.Marketplace().CatalogUpgrade, map[string]string{"namespace": "app", "name": "web"},
		`{"repo":"fake","chart":"demo","version":"1.1.0","values":"password: HELM-VALUE-SECRET"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("upgrade: %d %s", w.Code, w.Body)
	}
	e = hs.recorded(t, subject, "helm-upgrade", "app", "web", "HELM-VALUE-SECRET")
	if e.Detail["version"] != "1.1.0" || e.Detail["revision"] != float64(2) {
		t.Errorf("detail: %+v", e.Detail)
	}
}

// The UI installs through a background job: the record is written when it ends, still in the person's name.
func TestABackgroundCatalogInstallIsOnRecord(t *testing.T) {
	hs, subject := catalogHarness(t)
	if w := hs.act(hs.h.Marketplace().CatalogStartInstallJob, nil, installDemo); w.Code != http.StatusAccepted {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	hs.recorded(t, subject, "helm-install", "app", "web", "HELM-VALUE-SECRET")
}

// ---- clusters: SSH and kubeconfig ---------------------------------------------------

// secondCluster is another API server, told from the harness's own by the UID of kube-system.
func secondCluster(t *testing.T, hs *harness) (api *fakeAPI, kubeconfig string) {
	t.Helper()
	api = newFakeAPI(t)
	for uid, f := range map[string]*fakeAPI{"home-uid": hs.api, "edge-uid": api} {
		f.canned = map[string]any{"/api/v1/namespaces/kube-system": map[string]any{"apiVersion": "v1", "kind": "Namespace",
			"metadata": map[string]any{"name": "kube-system", "uid": uid}}}
	}
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: api.srv.Certificate().Raw})
	return api, fmt.Sprintf(`apiVersion: v1
kind: Config
current-context: edge
contexts: [{name: edge, context: {cluster: c, user: u}}]
clusters: [{name: c, cluster: {server: %q, certificate-authority-data: %s}}]
users: [{name: u, user: {token: KUBECONFIG-TOKEN-SECRET}}]
`, api.srv.URL, base64.StdEncoding.EncodeToString(ca))
}

func clusterHarness(t *testing.T) (*harness, string) {
	t.Helper()
	hs := provisionHarness(t)
	subject := hs.signIn(t)
	hs.api.grant("viewer", append([]string{"/nodes/create"}, allVinaireRights...)...)
	return hs, subject
}

// sshKeeps is a server that answers every script with what `cat` of its kubeconfig would, or refuses the login.
type sshKeeps struct{ kubeconfig string }

func (s sshKeeps) Run(context.Context, string, func(string)) error { return nil }
func (s sshKeeps) Capture(context.Context, string) (string, error) { return s.kubeconfig, nil }
func (s sshKeeps) Close() error                                    { return nil }

func TestAClusterMadeOverSSHIsOnRecordFromStartToEnd(t *testing.T) {
	for mode, origin := range map[string]string{provision.ModeImport: "ssh-import", provision.ModeCreate: "ssh-create"} {
		t.Run(mode, func(t *testing.T) {
			hs, subject := clusterHarness(t)
			edge, kubeconfig := secondCluster(t, hs)
			hs.h.SSHDial = func(context.Context, string, provision.Credentials, string) (provision.Runner, error) {
				if mode == provision.ModeCreate { // a whole installation is not faked: the run ends at the login
					return nil, errors.New("login refused for SSH-PASSWORD-VALUE")
				}
				return sshKeeps{kubeconfig}, nil
			}
			// the kubeconfig on a server names its loopback; the address given to the run replaces it
			kubeconfig = strings.Replace(kubeconfig, edge.srv.URL, "https://127.0.0.1:6443", 1)
			body := fmt.Sprintf(`{"provider":"k3s","name":"edge","serverUrl":%q,"node":%s}`, edge.srv.URL, sshNode)
			if w := hs.act(hs.h.ClusterAdmin().ClusterSSHStart(mode), nil, body); w.Code != http.StatusAccepted {
				t.Fatalf("%d %s", w.Code, w.Body)
			}
			secrets := []string{"SSH-PASSWORD-VALUE", "KUBECONFIG-TOKEN-SECRET"}
			e := hs.recorded(t, subject, "provision-cluster", "", "edge", secrets...)
			if e.Detail["mode"] != mode || e.Detail["host"] != "192.0.2.10" {
				t.Errorf("detail: %+v", e.Detail)
			}
			if mode == provision.ModeCreate {
				hs.recorded(t, subject, "provision-cluster-failed", "", "edge", secrets...)
				return
			}
			hs.recorded(t, subject, "provision-cluster-succeeded", "", "edge", secrets...)
			if e := hs.recorded(t, subject, "add_cluster", "", "edge", secrets...); e.Detail["origin"] != origin {
				t.Errorf("origin: %+v", e.Detail)
			}
		})
	}
}

func TestAnImportedKubeconfigIsOnRecord(t *testing.T) {
	hs, subject := clusterHarness(t)
	_, kubeconfig := secondCluster(t, hs)
	body, _ := json.Marshal(map[string]string{"name": "edge", "kubeconfig": kubeconfig})
	if w := hs.act(hs.h.ClusterAdmin().ImportKubeconfig, nil, string(body)); w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	e := hs.recorded(t, subject, "add_cluster", "", "edge", "KUBECONFIG-TOKEN-SECRET")
	if e.Detail["origin"] != "kubeconfig" {
		t.Errorf("detail: %+v", e.Detail)
	}
}

func TestADiscoveredClusterIsOnRecord(t *testing.T) {
	hs, subject := clusterHarness(t)
	edge, kubeconfig := secondCluster(t, hs)
	// discovery reads this machine's kubeconfig files: point all of them at the test's own
	dir := t.TempDir()
	path := filepath.Join(dir, "kubeconfig")
	if err := os.WriteFile(path, []byte(kubeconfig), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KUBECONFIG", path)
	t.Setenv("HOME", dir)
	t.Setenv("USERPROFILE", dir)
	t.Setenv("KUBERNETES_SERVICE_HOST", "")

	var found struct {
		Candidates []struct{ ID, Server string }
	}
	if w := hs.act(hs.h.ClusterAdmin().DiscoverClusters, nil, ""); w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &found) != nil {
		t.Fatalf("discover: %d %s", w.Code, w.Body)
	}
	for _, c := range found.Candidates {
		if c.Server != edge.srv.URL {
			continue
		}
		body, _ := json.Marshal(map[string]string{"id": c.ID, "name": "edge"})
		if w := hs.act(hs.h.ClusterAdmin().AddDiscoveredCluster, nil, string(body)); w.Code != http.StatusOK {
			t.Fatalf("add: %d %s", w.Code, w.Body)
		}
		e := hs.recorded(t, subject, "add_cluster", "", "edge", "KUBECONFIG-TOKEN-SECRET")
		if e.Detail["origin"] != "discovered" {
			t.Errorf("detail: %+v", e.Detail)
		}
		return
	}
	t.Fatalf("the cluster was not discovered: %+v", found)
}

// ---- Keycloak's sign-in theme -------------------------------------------------------

func TestTheKeycloakThemeChangeIsOnRecordWithoutThePassword(t *testing.T) {
	kc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/realms/master/protocol/openid-connect/token":
			_ = r.ParseForm()
			if r.Form.Get("password") != "kc-admin-pass" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`{"access_token":"KC-ACCESS-TOKEN"}`))
		case r.URL.Path == "/admin/serverinfo":
			_, _ = w.Write([]byte(`{"themes":{"login":[{"name":"vinaire"}]}}`))
		case r.URL.Path == "/admin/realms/vinaire" && r.Method == http.MethodGet:
			_, _ = w.Write([]byte(`{"realm":"vinaire"}`))
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	t.Cleanup(kc.Close)
	hs := changeHarness(t, nil)
	subject := hs.signIn(t)
	hs.api.grant("viewer", allVinaireRights...)
	docs := newFakeDocs(true)
	raw, _ := json.Marshal(map[string]string{"keycloakUrl": kc.URL, "realm": "vinaire", "issuer": kc.URL + "/realms/vinaire", "clientId": "vinaire"})
	_ = docs.SaveDoc(context.Background(), "auth-oidc", raw)
	hs.h.AuthDocs, hs.h.OIDCAllowInsecure, hs.h.ProvisionAllowInsecure = docs, true, true
	secrets := []string{"kc-admin-pass", "KC-ACCESS-TOKEN", "WRONG-ADMIN-PASS"}

	if w := hs.act(hs.h.SignIn().KeycloakLoginTheme, nil, `{"adminUser":"admin","adminPassword":"WRONG-ADMIN-PASS"}`); w.Code != http.StatusUnauthorized {
		t.Fatalf("wrong password: %d %s", w.Code, w.Body)
	}
	hs.recorded(t, subject, "keycloak-login-theme-failed", "", "vinaire", secrets...)
	if w := hs.act(hs.h.SignIn().KeycloakLoginTheme, nil, `{"adminUser":"admin","adminPassword":"kc-admin-pass"}`); w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if e := hs.recorded(t, subject, "keycloak-login-theme", "", "vinaire", secrets...); e.Detail["result"] != "updated" {
		t.Errorf("detail: %+v", e.Detail)
	}
}

// ---- port-forward -------------------------------------------------------------------

// podServer answers the port-forward subresource as a kubelet would, with a web page behind every port.
func podServer(w http.ResponseWriter, r *http.Request) bool {
	if !strings.HasSuffix(r.URL.Path, "/portforward") {
		return false
	}
	if _, err := httpstream.Handshake(r, w, []string{"portforward.k8s.io"}); err != nil {
		return true
	}
	conn := spdy.NewResponseUpgrader().UpgradeResponse(w, r, func(s httpstream.Stream, replied <-chan struct{}) error {
		go func() {
			<-replied
			if s.Headers().Get("streamType") == "data" {
				buf := make([]byte, 4096)
				_, _ = s.Read(buf)
				_, _ = io.WriteString(s, "HTTP/1.1 200 OK\r\nContent-Length: 2\r\nConnection: close\r\n\r\nok")
			}
			_ = s.Close()
		}()
		return nil
	})
	if conn != nil {
		<-conn.CloseChan()
	}
	return true
}

func TestAPortForwardIsOnRecordForEveryPersonWhoOpensIt(t *testing.T) {
	hs := changeHarness(t, nil)
	subject := hs.signIn(t)
	hs.api.handle = podServer
	// a pod name of its own: the record is deduplicated for a minute across the whole process
	pod := fmt.Sprintf("web-%d", time.Now().UnixNano())
	params := map[string]string{"cluster": "home", "namespace": "app", "pod": pod, "target": "8080", "*": ""}
	open := func() {
		t.Helper()
		if w := hs.act(hs.h.PortForwardProxy, params, ""); w.Code != http.StatusOK || w.Body.String() != "ok" {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
	}
	open()
	if e := hs.recorded(t, subject, "portforward", "app", pod, "Bearer viewer"); e.Detail["port"] != float64(8080) {
		t.Errorf("detail: %+v", e.Detail)
	}
	// two pasted tokens have no display name, and are still two people: each is on record
	for _, tok := range []string{"first", "second"} {
		hs.mgr.Sessions.Delete("sess-viewer")
		if err := hs.mgr.Sessions.Create(&authn.Session{ID: "sess-viewer", K8sToken: tok, ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
			t.Fatal(err)
		}
		open()
	}
	if got := hs.records(t); len(got) != 3 {
		t.Errorf("%d records for three people: %+v", len(got), got)
	}
}

// ---- Deployment rollback ------------------------------------------------------------

func TestADeploymentRollbackIsOnRecord(t *testing.T) {
	deployment := kind("apps/v1", "Deployment", object("web", map[string]any{
		"spec": map[string]any{"selector": map[string]any{"matchLabels": map[string]any{"a": "b"}}, "template": map[string]any{}}}))
	deployment["metadata"].(map[string]any)["uid"] = "dep-uid"
	rs := object("web-1", map[string]any{"spec": map[string]any{"template": map[string]any{"spec": map[string]any{"containers": []any{
		map[string]any{"name": "c", "image": "nginx:1", "env": []any{map[string]any{"name": "PASSWORD", "value": "TEMPLATE-SECRET"}}}}}}}})
	meta := rs["metadata"].(map[string]any)
	meta["annotations"] = map[string]any{"deployment.kubernetes.io/revision": "1"}
	meta["ownerReferences"] = []any{map[string]any{"apiVersion": "apps/v1", "kind": "Deployment", "name": "web", "uid": "dep-uid"}}
	hs := changeHarness(t, map[string]any{
		"/apis/apps/v1/namespaces/app/deployments/web": deployment,
		"/apis/apps/v1/namespaces/app/replicasets":     kind("apps/v1", "ReplicaSetList", map[string]any{"items": []any{rs}}),
	})
	subject := hs.signIn(t)
	if w := hs.act(hs.h.RollbackDeployment, map[string]string{"namespace": "app", "name": "web"}, `{"revision":1}`); w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if e := hs.recorded(t, subject, "rollback", "app", "web", "TEMPLATE-SECRET"); e.Detail["revision"] != float64(1) {
		t.Errorf("detail: %+v", e.Detail)
	}
}
