package gitops

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"k8s.io/client-go/rest"
)

// Audit 16, VNR-32: the API server answers a manifest that doesn't fit the schema with a plain 500 — no reason, no
// details, only a text. With several replicas the cause is still told, in fixed words; the text never is. The answers
// below are API server 1.37's own, with the field names and values replaced by a marker.

const typedPatch = "failed to create typed patch object (apps/app-config; apps/v1, Kind=Deployment): "

var schemaAnswers = map[string]struct{ message, want string }{
	"unknown field at the root": {
		"failed to create typed patch object (apps/unknown-field; /v1, Kind=ConfigMap): ." + canary + ": field not declared in schema",
		"a field the schema doesn't know",
	},
	"unknown field":                  {typedPatch + ".spec." + canary + ": field not declared in schema", "a field the schema doesn't know at spec…"},
	"unknown field with a safe name": {typedPatch + ".spec.replicas: field not declared in schema", "a field the schema doesn't know at spec…"},
	"unknown field in a list item": {
		typedPatch + `.spec.template.spec.containers[name="a\"].` + canary + `"].prots: field not declared in schema`,
		"a field the schema doesn't know at spec.template.spec.containers[…]",
	},
	"wrong type":                      {typedPatch + ".spec.replicas: expected numeric (int or float), got string", "a value of the wrong type at spec.replicas"},
	"wrong type, the value is quoted": {typedPatch + ".spec.paused: expected boolean, got &{" + canary + "}", "a value of the wrong type at spec…"},
	"several errors": {
		typedPatch + "errors:\n" +
			"  .data." + canary + ": expected string, got &value.valueUnstructured{Value:\"" + canary + "\"}\n" +
			"  .spec.template.spec.containers[name=\"" + canary + "\"].ports[containerPort=\"80\",protocol=\"TCP\"].containerPort: expected numeric (int or float), got string\n" +
			"  .spec." + canary + ": field not declared in schema\n" +
			"  .spec.replicas: expected numeric (int or float), got string",
		"a value of the wrong type at data[…]; a value of the wrong type at spec.template.spec.containers[…].ports[…].containerPort; " +
			"a field the schema doesn't know at spec…; and 1 more",
	},
	"another complaint":        {typedPatch + `.spec.template.spec.containers: duplicate entries for key [name="` + canary + `"]`, "the manifest doesn't match the schema"},
	"words we don't know":      {typedPatch + canary + " is not what we expected", "the manifest doesn't match the schema"},
	"nothing after the prefix": {"failed to create typed patch object " + canary, "the manifest doesn't match the schema"},
}

// schemaAPI answers every patch as API server 1.37 does a manifest that doesn't fit; exists says whether a Get finds
// the object (a missing one is only refused when it is applied).
func schemaAPI(t *testing.T, message string, exists bool) *httptest.Server {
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
			version := m{"groupVersion": "broken.example/v1", "version": "v1"}
			send(w, 200, m{"kind": "APIGroupList", "apiVersion": "v1", "groups": []any{m{"name": "broken.example", "versions": []any{version}, "preferredVersion": version}}})
		case r.URL.Path == "/apis/broken.example/v1":
			send(w, 503, m{"kind": "Status", "apiVersion": "v1", "status": "Failure", "message": canary, "code": 503})
		case r.URL.Path == "/api/v1":
			send(w, 200, m{"kind": "APIResourceList", "groupVersion": "v1", "resources": []any{m{"name": "configmaps", "namespaced": true, "kind": "ConfigMap", "verbs": []string{"get", "patch"}}}})
		case r.Method == http.MethodGet && exists:
			send(w, 200, m{"apiVersion": "v1", "kind": "ConfigMap", "metadata": m{"name": "app-config", "namespace": "web"}})
		case r.Method == http.MethodGet:
			send(w, 404, m{"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": "NotFound", "code": 404})
		default:
			send(w, 500, m{"kind": "Status", "apiVersion": "v1", "metadata": m{}, "status": "Failure", "message": message, "code": 500})
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// syncAgainst runs one "Sync now" of the leader against srv: it checks, and applies what is missing.
func syncAgainst(t *testing.T, yaml string, srv *httptest.Server) (follower *Manager, st Status) {
	t.Helper()
	leader, follower, id := pair(t, yaml)
	leader.newApplier = func(_ *rest.Config, src Source) (Applier, error) { return NewApplier(&rest.Config{Host: srv.URL}, src) }
	rt, ok := leader.hasSource(id)
	if !ok {
		t.Fatal("no such source")
	}
	leader.reconcile(context.Background(), rt, Caller{Name: "alice"})
	raw, _ := leader.store.LoadDoc(context.Background(), statusDocName)
	st = statusOn(t, follower, id)
	for what, s := range map[string]string{"the shared document": string(raw), "the follower": asJSON(t, st), "the leader": asJSON(t, statusOn(t, leader, id))} {
		if strings.Contains(s, canary) {
			t.Errorf("%s holds foreign text: %s", what, s)
		}
	}
	return follower, st
}

func TestEveryReplicaTellsWhatTheSchemaRefused(t *testing.T) {
	for name, c := range schemaAnswers {
		for path, exists := range map[string]bool{"check": true, "apply": false} {
			t.Run(name+"/"+path, func(t *testing.T) {
				_, st := syncAgainst(t, cmYAML, schemaAPI(t, c.message, exists))
				want := "couldn't be checked or applied (" + c.want + "); the details aren't shared between replicas"
				if len(st.Objects) != 1 || st.Objects[0].Message != want || !st.DetailsWithheld {
					t.Errorf("got %s\nwant %q", asJSON(t, st), want)
				}
			})
		}
	}
}

func TestEveryReplicaTellsAnUnknownKindFromAFailedDiscovery(t *testing.T) {
	for name, c := range map[string]struct{ apiVersion, kind, want string }{
		"no such kind":             {"v1", "Widget", "the cluster doesn't serve this kind — is its CustomResourceDefinition installed?"},
		"no such group":            {canary + ".example/v1", "Widget", "the cluster doesn't serve this kind — is its CustomResourceDefinition installed?"},
		"the group can't be asked": {"broken.example/v1", "Widget", "the cluster's API discovery failed"},
	} {
		t.Run(name, func(t *testing.T) {
			yaml := "apiVersion: " + c.apiVersion + "\nkind: " + c.kind + "\nmetadata:\n  name: one\n"
			leader, follower, id := pair(t, yaml)
			srv := schemaAPI(t, "", true)
			leader.newApplier = func(_ *rest.Config, src Source) (Applier, error) { return NewApplier(&rest.Config{Host: srv.URL}, src) }
			poll(t, leader, id)
			st := statusOn(t, follower, id)
			want := "couldn't be checked or applied (" + c.want + "); the details aren't shared between replicas"
			if len(st.Objects) != 1 || st.Objects[0].Message != want {
				t.Errorf("got %s\nwant %q", asJSON(t, st), want)
			}
		})
	}
}

// Whatever the text after its start says, only the fixed sentences and words of the closed list come out.
func FuzzSchemaCause(f *testing.F) {
	for _, c := range schemaAnswers {
		f.Add(strings.TrimPrefix(c.message, schemaErrorStart))
	}
	f.Add(" (a/b; c): errors:\n  .x[\": \n  .data.y: expected z")
	f.Fuzz(func(t *testing.T, s string) {
		out := schemaCause(schemaErrorStart + s)
		if out == "" || len(out) > maxCauseText {
			t.Fatalf("%q from %q", out, s)
		}
		for _, part := range strings.Split(out, "; ") {
			if n, ok := strings.CutPrefix(part, "and "); ok && isNumber(strings.TrimSuffix(n, " more")) {
				continue
			}
			what, path, _ := strings.Cut(part, " at ")
			if what != causeUnknownField && what != causeWrongType && what != causeSchema {
				t.Fatalf("%q from %q is not one of the sentences", part, s)
			}
			for _, w := range strings.FieldsFunc(path, func(r rune) bool { return r == '.' || r == '[' || r == ']' || r == '…' }) {
				if !safeFields[w] && !isIndex(w) {
					t.Fatalf("%q from %q is not a word of the closed list", w, s)
				}
			}
		}
	})
}

func isNumber(s string) bool { _, err := strconv.Atoi(s); return err == nil }
