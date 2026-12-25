package clusters

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// Every candidate found is probed on a goroutine of its own, and listed with the answer or without one.
func TestDiscoveryListsACandidateWhoseServerDoesNotAnswer(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "kc")
	kc := `apiVersion: v1
kind: Config
clusters:
- name: c
  cluster: {server: "https://127.0.0.1:1"}
users:
- name: u
  user: {token: t}
contexts:
- name: dead
  context: {cluster: c, user: u}
`
	if err := os.WriteFile(path, []byte(kc), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	t.Setenv("KUBECONFIG", path) // never this machine's own
	t.Setenv("HOME", dir)
	t.Setenv("USERPROFILE", dir)
	res := Discover(context.Background(), DiscoverOptions{})
	if len(res.Candidates) != 1 || res.Candidates[0].Name != "dead" || res.Candidates[0].Server != "https://127.0.0.1:1" || res.Candidates[0].Reachable {
		t.Fatalf("%+v", res.Candidates)
	}
}
