package gitops

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/go-git/go-git/v5/plumbing"
	"k8s.io/client-go/rest"
)

// Roadmap Phase 178 (audit VNR-30): with several replicas the cause of an error is still told, built from closed
// vocabularies — never from the text of the API server, the repository or a manifest.

const canary = "hunter2"

// refusingAPI serves just enough of an API server for the real applier: discovery, one ConfigMap, and a refusal of
// every server-side apply whose text quotes a value.
func refusingAPI(t *testing.T) *httptest.Server {
	t.Helper()
	send := func(w http.ResponseWriter, code int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(v)
	}
	type m = map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api":
			send(w, 200, m{"kind": "APIVersions", "versions": []string{"v1"}})
		case r.URL.Path == "/apis":
			send(w, 200, m{"kind": "APIGroupList", "apiVersion": "v1", "groups": []any{}})
		case r.URL.Path == "/api/v1":
			send(w, 200, m{"kind": "APIResourceList", "groupVersion": "v1", "resources": []any{m{"name": "configmaps", "namespaced": true, "kind": "ConfigMap", "verbs": []string{"get", "patch"}}}})
		case r.Method == http.MethodGet:
			send(w, 200, m{"apiVersion": "v1", "kind": "ConfigMap", "metadata": m{"name": "app-config", "namespace": "web"}})
		default:
			cause := func(field string) m {
				return m{"reason": "FieldValueInvalid", "field": field, "message": `Invalid value: "` + canary + `-in-a-cause"`}
			}
			send(w, 422, m{"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": "Invalid", "code": 422,
				"message": `ConfigMap "app-config" is invalid: data[` + canary + `-key]: Invalid value: "` + canary + `-in-the-message"`,
				"details": m{"causes": []any{cause("data[" + canary + "-key]"), cause("metadata.labels"), cause("spec.template.spec.containers[0].image"), cause("spec.replicas")}}})
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// noSecretAnywhere fails if the canary is in the stored document or in either replica's view.
func noSecretAnywhere(t *testing.T, leader, follower *Manager, id string) {
	t.Helper()
	raw, _ := leader.store.LoadDoc(context.Background(), statusDocName)
	for what, s := range map[string]string{"the shared document": string(raw), "the leader": asJSON(t, statusOn(t, leader, id)), "the follower": asJSON(t, statusOn(t, follower, id))} {
		if strings.Contains(s, canary) {
			t.Errorf("%s holds the value: %s", what, s)
		}
	}
	if l, f := asJSON(t, statusOn(t, leader, id)), asJSON(t, statusOn(t, follower, id)); l != f {
		t.Errorf("the replicas disagree:\nleader   %s\nfollower %s", l, f)
	}
}

func TestEveryReplicaTellsWhichFieldsTheClusterRefused(t *testing.T) {
	leader, follower, id := pair(t, cmYAML)
	srv := refusingAPI(t)
	leader.newApplier = func(_ *rest.Config, src Source) (Applier, error) { return NewApplier(&rest.Config{Host: srv.URL}, src) }
	poll(t, leader, id)
	noSecretAnywhere(t, leader, follower, id)
	st := statusOn(t, follower, id)
	want := "couldn't be checked or applied (Invalid: FieldValueInvalid at data[…]; FieldValueInvalid at metadata.labels; " +
		"FieldValueInvalid at spec.template.spec.containers[0].image; and 1 more); the details aren't shared between replicas"
	if len(st.Objects) != 1 || st.Objects[0].Message != want {
		t.Fatalf("got %s\nwant %q", asJSON(t, st), want)
	}
	if !st.DetailsWithheld {
		t.Error("the page is not told that there is more to see")
	}
}

func TestAFieldPathNeverCarriesAKeyFromAnObject(t *testing.T) {
	for in, want := range map[string]string{
		"spec.replicas": "spec.replicas",
		".spec.template.spec.containers[name=\"hunter2\"].image": "spec.template.spec.containers[…].image",
		"spec.containers[0].env[name=\"a]b.hunter2\"].value":     "spec.containers[0].env[…].value",
		"data[hunter2]":                           "data[…]",
		"data.hunter2":                            "data[…]",
		".data.name":                              "data[…]",
		"stringData[tls.key]":                     "stringData[…]",
		"binaryData.hunter2":                      "binaryData[…]",
		"metadata.labels.hunter2.example.com/x":   "metadata.labels[…]",
		"metadata.annotations[hunter2]":           "metadata.annotations[…]",
		"spec.selector.matchLabels.hunter2":       "spec.selector.matchLabels[…]",
		"spec.selector.hunter2":                   "spec.selector[…]",
		"spec.template.spec.nodeSelector.hunter2": "spec.template.spec.nodeSelector[…]",
		"spec.values.hunter2.password":            "spec…",
		"hunter2":                                 "",
		"spec.ports[80001234].port":               "spec.ports[…].port",
		"<nil>":                                   "",
		"":                                        "",
		strings.Repeat("spec.", 100) + "replicas": strings.TrimSuffix(strings.Repeat("spec.", maxPathSegments), ".") + "…",
	} {
		if got := safeFieldPath(in); got != want {
			t.Errorf("safeFieldPath(%q) = %q, want %q", in, got, want)
		}
	}
}

func FuzzSafeFieldPath(f *testing.F) {
	for _, s := range []string{"data[x]", "spec.containers[name=\"x\"].image", ".metadata.labels.a/b", "spec[[[", "a.\"]"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		out := safeFieldPath(s)
		if len(out) > 300 {
			t.Fatalf("%d bytes from %q", len(out), s)
		}
		for _, part := range strings.FieldsFunc(out, func(r rune) bool { return r == '.' || r == '[' || r == ']' || r == '…' }) {
			if !safeFields[part] && !isIndex(part) {
				t.Fatalf("%q from %q is not a word of the closed list", part, s)
			}
		}
	})
}

func TestEveryReplicaTellsWhereAManifestIsBroken(t *testing.T) {
	const first = "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: one\n---\n" // lines 1-5
	for name, c := range map[string]struct{ yaml, want string }{
		"bad syntax": {first + "apiVersion: v1\nkind: ConfigMap\nstringData:\n  password: " + canary + ": x\n", "manifests: k8s/a.yaml, line 9: not valid YAML or JSON"},
		"bad type":   {first + "apiVersion: v1\n\t" + canary + "\n", "manifests: k8s/a.yaml, line 7: not valid YAML or JSON"},
		"bad JSON":   {"{\n \"apiVersion\": \"v1\",\n \"password\": \"x\" " + canary + "\n}\n", "manifests: k8s/a.yaml, line 3: not valid YAML or JSON"},
		"no name":    {first + "apiVersion: v1\nkind: Secret\nstringData:\n  p: " + canary + "\n", "manifests: k8s/a.yaml, line 6: an object without metadata.name"},
		"no kind":    {first + canary + ": x\n", "manifests: k8s/a.yaml, line 6: a document without apiVersion/kind"},
		"twice":      {first + first, "manifests: k8s/a.yaml, line 6: an object is defined twice"},
	} {
		t.Run(name, func(t *testing.T) {
			leader, follower, id := pair(t, c.yaml)
			poll(t, leader, id)
			noSecretAnywhere(t, leader, follower, id)
			st := statusOn(t, follower, id)
			if st.Phase != PhaseError || st.Message != c.want || !st.DetailsWithheld {
				t.Errorf("got %s\nwant %q", asJSON(t, st), c.want)
			}
		})
	}
}

func TestEveryReplicaTellsWhyGitFailed(t *testing.T) {
	// what go-git returns: a request's error inside its own wrapper, which doesn't unwrap
	request := func(err error) error {
		return plumbing.NewUnexpectedError(&url.Error{Op: "Post", URL: "https://git.example/" + canary, Err: err})
	}
	dial := func(err error) error { return &net.OpError{Op: "dial", Net: "tcp", Err: err} }
	for name, c := range map[string]struct {
		err  error
		want string
	}{
		"DNS":           {request(dial(&net.DNSError{Err: "no such host", Name: canary})), "git: the repository's host name couldn't be resolved (DNS)"},
		"certificate":   {request(&tls.CertificateVerificationError{Err: x509.UnknownAuthorityError{}}), "git: TLS with the repository's server failed (certificate or handshake)"},
		"TLS alert":     {request(&net.OpError{Op: "remote error", Err: errors.New(canary)}), "git: TLS with the repository's server failed (certificate or handshake)"},
		"timeout":       {request(dial(os.ErrDeadlineExceeded)), "git: the repository's server didn't answer in time (timeout)"},
		"deadline":      {context.DeadlineExceeded, "git: the repository's server didn't answer in time (timeout)"},
		"refused":       {request(dial(errors.New("refusing to connect to " + canary))), "git: couldn't connect to the repository's server"},
		"denied":        {friendlyGitError(errNeedsToken), "git: access denied: the repository needs a (valid) access token"},
		"anything else": {errors.New("remote said: " + canary), "git: the repository couldn't be read"},
	} {
		t.Run(name, func(t *testing.T) {
			leader, follower, id := pair(t, cmYAML)
			leader.fetcher.(*fakeGit).fetchErr = c.err
			poll(t, leader, id)
			noSecretAnywhere(t, leader, follower, id)
			if st := statusOn(t, follower, id); st.Message != c.want || st.DetailsWithheld {
				t.Errorf("got %s\nwant %q", asJSON(t, st), c.want)
			}
		})
	}
}

// Whatever a file holds, what is shared about it is its name, a line inside it and one of the fixed sentences.
func FuzzSharedManifestError(f *testing.F) {
	for _, s := range []string{"a: b: c\n", "---\n---\n\t", "{\"a\": }", "apiVersion: v1\nkind: List\nitems: 1\n", "--- x\n", "\"0", "# c\n---\nkind: x\n"} {
		f.Add([]byte(s))
	}
	sentences := []string{manifestSyntax, manifestNoKind, manifestNoName, manifestGenerateName, manifestTwice, manifestTooMany, manifestBadList}
	f.Fuzz(func(t *testing.T, data []byte) {
		_, err := ParseManifests(map[string][]byte{"k8s/a.yaml": data})
		if err == nil {
			return
		}
		got := sharedManifestText(err)
		rest, ok := strings.CutPrefix(got, "k8s/a.yaml, line ")
		num, what, found := strings.Cut(rest, ": ")
		line, convErr := strconv.Atoi(num)
		if !ok || !found || convErr != nil || line < 1 || line > bytes.Count(data, []byte("\n"))+1 || !slices.Contains(sentences, what) {
			t.Fatalf("%q from %q", got, data)
		}
	})
}
