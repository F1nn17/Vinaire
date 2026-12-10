package clusters

import (
	"strings"
	"testing"
)

func TestSealForBindsTheNameAndV1StillOpens(t *testing.T) {
	key, _ := GenerateKey()
	c, _ := NewCipher(key)

	v2 := c.SealFor([]byte("secret"), "doc-a")
	if !strings.HasPrefix(string(v2), sealedPrefixV2) || !IsSealed(v2) {
		t.Fatalf("not a v2 blob: %s", v2)
	}
	plain, reseal, err := c.OpenReportFor(v2, "doc-a")
	if err != nil || string(plain) != "secret" || reseal {
		t.Fatalf("v2 round trip: %q %v %v", plain, reseal, err)
	}
	if _, _, err := c.OpenReportFor(v2, "doc-b"); err == nil {
		t.Error("a blob copied to another entry must not open")
	}
	if _, _, err := c.OpenReport(v2); err == nil {
		t.Error("a bound blob must not open without its name")
	}

	// data sealed before the format existed opens under any name and asks to be re-sealed
	v1 := c.Seal([]byte("old"))
	plain, reseal, err = c.OpenReportFor(v1, "doc-a")
	if err != nil || string(plain) != "old" || !reseal {
		t.Fatalf("v1 must open and ask for a reseal: %q %v %v", plain, reseal, err)
	}
}

func TestUnsealedDataIsRefusedWithAKeyUnlessMigrating(t *testing.T) {
	key, _ := GenerateKey()
	c, _ := NewCipher(key)
	if _, _, err := c.OpenReport([]byte(`[{"name":"planted"}]`)); err == nil {
		t.Fatal("plaintext accepted with a key configured")
	}
	t.Setenv(AllowPlaintextEnv, "true")
	if p, reseal, err := c.OpenReport([]byte(`[]`)); err != nil || !reseal || string(p) != "[]" {
		t.Fatalf("migration path: %q %v %v", p, reseal, err)
	}
}

func TestStoredKubeconfigIsHeldToTheImportRules(t *testing.T) {
	bad := map[string]string{
		"exec": `apiVersion: v1
kind: Config
clusters: [{name: c, cluster: {server: "https://10.0.0.1:6443"}}]
users: [{name: u, user: {exec: {apiVersion: client.authentication.k8s.io/v1, command: /bin/sh}}}]
contexts: [{name: x, context: {cluster: c, user: u}}]
current-context: x
`,
		"file reference": `apiVersion: v1
kind: Config
clusters: [{name: c, cluster: {server: "https://10.0.0.1:6443"}}]
users: [{name: u, user: {client-key: /etc/shadow, client-certificate-data: YWJj}}]
contexts: [{name: x, context: {cluster: c, user: u}}]
current-context: x
`,
		"proxy-url": `apiVersion: v1
kind: Config
clusters: [{name: c, cluster: {server: "https://10.0.0.1:6443", proxy-url: "http://evil:3128"}}]
users: [{name: u, user: {token: t}}]
contexts: [{name: x, context: {cluster: c, user: u}}]
current-context: x
`,
		"link-local server": `apiVersion: v1
kind: Config
clusters: [{name: c, cluster: {server: "https://169.254.169.254"}}]
users: [{name: u, user: {token: t}}]
contexts: [{name: x, context: {cluster: c, user: u}}]
current-context: x
`,
	}
	for name, kc := range bad {
		if _, err := RESTConfigFromKubeconfig([]byte(kc)); err == nil {
			t.Errorf("%s: a stored kubeconfig with this was accepted", name)
		}
	}
	good := `apiVersion: v1
kind: Config
clusters: [{name: c, cluster: {server: "https://10.0.0.1:6443"}}]
users: [{name: u, user: {token: t}}]
contexts: [{name: x, context: {cluster: c, user: u}}]
current-context: x
`
	if cfg, err := RESTConfigFromKubeconfig([]byte(good)); err != nil || cfg.BearerToken != "t" {
		t.Errorf("a normal kubeconfig was refused: %v", err)
	}
}
