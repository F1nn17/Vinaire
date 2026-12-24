package clusters

// The failure paths of the registry, of local discovery and of the stores' updates (Roadmap Phase 143).

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"k8s.io/client-go/rest"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
)

// The one property everything else stands on: a client made for a person's token carries no other credential.
func TestAClientForATokenCarriesNoneOfTheBackendsCredentials(t *testing.T) {
	e := &Entry{Name: "c", RESTConfig: &rest.Config{
		Host: "https://api.example:6443", BearerToken: "backend", BearerTokenFile: "/var/run/token", Username: "u", Password: "p",
		TLSClientConfig: rest.TLSClientConfig{CAData: []byte("ca"), CertData: []byte("c"), KeyData: []byte("k"), CertFile: "c.pem", KeyFile: "k.pem"},
		AuthProvider:    &clientcmdapi.AuthProviderConfig{Name: "gcp"},
		ExecProvider:    &clientcmdapi.ExecConfig{Command: "helper"},
	}}
	got := e.RESTConfigForToken("person")
	if got.BearerToken != "person" || got.BearerTokenFile != "" || got.Username != "" || got.Password != "" || got.CertData != nil ||
		got.KeyData != nil || got.CertFile != "" || got.KeyFile != "" || got.AuthProvider != nil || got.ExecProvider != nil {
		t.Errorf("credentials left in the copy: %+v", got)
	}
	if string(got.CAData) != "ca" || got.Host != e.RESTConfig.Host {
		t.Error("the server or its CA was lost")
	}
	if e.RESTConfig.BearerToken != "backend" || e.RESTConfig.Password != "p" || e.RESTConfig.ExecProvider == nil {
		t.Error("the entry's own configuration was changed")
	}
}

func TestTheRegistryRefusesNamesItDoesNotHaveAndStopsWhatItRemoves(t *testing.T) {
	r := NewRegistry()
	if _, ok := r.Resolve(""); ok || !r.Empty() || r.Default() != nil {
		t.Error("an empty registry resolved something")
	}
	stopped := map[string]int{}
	r.SetLifecycleHook(func(e *Entry) func() { return func() { stopped[e.Name]++ } })
	r.AddDynamic(&Entry{Name: "a"})
	r.AddDynamic(&Entry{Name: "b"})
	if _, ok := r.Resolve("nope"); ok {
		t.Error("an unknown name was resolved to another cluster")
	}
	if r.Remove("nope") {
		t.Error("removed what was not there")
	}
	if !r.Remove("a") || stopped["a"] != 1 || stopped["b"] != 0 {
		t.Errorf("remove: %v", stopped)
	}
	if e, ok := r.Resolve(""); !ok || e.Name != "b" || strings.Join(r.Names(), ",") != "b" {
		t.Errorf("after removing the default: %v %v", e, r.Names())
	}
	if (&Entry{}).Type() != TypeUnknown {
		t.Error("an undetected type is not unknown")
	}
}

func TestDiscoveryRefusesInsideAClusterAndUnknownIDs(t *testing.T) {
	t.Setenv("KUBERNETES_SERVICE_HOST", "10.0.0.1")
	if res := Discover(context.Background(), DiscoverOptions{}); res.Available || res.Reason == "" || len(res.Candidates)+len(res.SearchedPaths) != 0 {
		t.Errorf("discovery in a pod: %+v", res)
	}
	if _, _, err := ExtractCandidate("x", nil); err == nil {
		t.Error("a candidate was extracted in a pod")
	}
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("USERPROFILE", dir)
	path := filepath.Join(dir, "kc")
	kc := `apiVersion: v1
kind: Config
clusters: [{name: c, cluster: {server: "https://10.1.2.3:6443"}}]
users: [{name: u, user: {exec: {apiVersion: client.authentication.k8s.io/v1, command: rm}}}]
contexts: [{name: x, context: {cluster: c, user: u}}]
`
	if err := os.WriteFile(path, []byte(kc), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KUBECONFIG", path+string(os.PathListSeparator)+path+string(os.PathListSeparator)+filepath.Join(dir, "missing"))
	// only an id a fresh scan produces counts: a path, or anything else, is not one
	for _, id := range []string{"", path, "0000000000000000"} {
		if _, _, err := ExtractCandidate(id, nil); !errors.Is(err, ErrNoSuchCandidate) {
			t.Errorf("%q: %v", id, err)
		}
	}
	// the right id of a context that runs a command is still refused
	if _, _, err := ExtractCandidate(candidateID(path, "x"), nil); err == nil || errors.Is(err, ErrNoSuchCandidate) {
		t.Errorf("an exec credential: %v", err)
	}
	n := 0
	for _, p := range searchPaths([]string{path, " ", path}) {
		if p == path {
			n++
		}
	}
	if n != 1 {
		t.Errorf("a path is scanned %d times", n)
	}
}

// onlyLoadSave is a store with no atomic update of its own.
type onlyLoadSave struct {
	list            []StoredCluster
	doc             []byte
	loadErr         error
	saves, docSaves int
}

func (s *onlyLoadSave) Kind() string                                  { return "test" }
func (s *onlyLoadSave) Encrypted() bool                               { return false }
func (s *onlyLoadSave) Load(context.Context) ([]StoredCluster, error) { return s.list, s.loadErr }
func (s *onlyLoadSave) Save(_ context.Context, l []StoredCluster) error {
	s.saves++
	s.list = l
	return nil
}
func (s *onlyLoadSave) LoadDoc(context.Context, string) ([]byte, error) { return s.doc, s.loadErr }
func (s *onlyLoadSave) SaveDoc(_ context.Context, _ string, b []byte) error {
	s.docSaves++
	s.doc = b
	return nil
}

func TestAFailedUpdateSavesNothing(t *testing.T) {
	ctx := context.Background()
	no := errors.New("no")
	file, err := NewFileStore(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Save(ctx, []StoredCluster{{Name: "keep"}}); err != nil {
		t.Fatal(err)
	}
	if err := file.SaveDoc(ctx, "d", []byte("keep")); err != nil {
		t.Fatal(err)
	}
	plain := &onlyLoadSave{list: []StoredCluster{{Name: "keep"}}, doc: []byte("keep")}
	for name, st := range map[string]interface {
		Store
		DocStore
	}{"file": file, "load and save": plain} {
		if err := UpdateRegistry(ctx, st, func([]StoredCluster) ([]StoredCluster, error) { return nil, no }); !errors.Is(err, no) {
			t.Errorf("%s: %v", name, err)
		}
		if err := UpdateDocument(ctx, st, "d", func([]byte) ([]byte, bool, error) { return []byte("lost"), true, no }); !errors.Is(err, no) {
			t.Errorf("%s: %v", name, err)
		}
		if err := UpdateDocument(ctx, st, "d", func([]byte) ([]byte, bool, error) { return []byte("lost"), false, nil }); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		list, _ := st.Load(ctx)
		doc, _ := st.LoadDoc(ctx, "d")
		if len(list) != 1 || list[0].Name != "keep" || string(doc) != "keep" {
			t.Errorf("%s: changed to %v %q", name, list, doc)
		}
	}
	if plain.saves+plain.docSaves != 0 {
		t.Errorf("saved %d times", plain.saves+plain.docSaves)
	}
	plain.loadErr = no
	ran := false
	_ = UpdateRegistry(ctx, plain, func(l []StoredCluster) ([]StoredCluster, error) { ran = true; return l, nil })
	_ = UpdateDocument(ctx, plain, "d", func(b []byte) ([]byte, bool, error) { ran = true; return b, true, nil })
	if ran || plain.saves+plain.docSaves != 0 {
		t.Error("a store that cannot be read was written over")
	}
}

func TestAClusterThatDoesNotAnswerIsNotVerified(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusUnauthorized) }))
	defer srv.Close()
	e, err := EntryFromRESTConfig("c", &rest.Config{Host: srv.URL, TLSClientConfig: rest.TLSClientConfig{Insecure: true}}, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := VerifyConnection(e); err == nil || !strings.Contains(err.Error(), "connect to cluster") {
		t.Errorf("%v", err)
	}
}
