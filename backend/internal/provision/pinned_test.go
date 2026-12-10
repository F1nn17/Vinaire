package provision

import (
	"strings"
	"testing"
)

func TestK3sInstallerIsPinned(t *testing.T) {
	if !sha256Re.MatchString(k3sInstallerSHA256) {
		t.Fatal("the k3s installer's sha256 is not a digest")
	}
	if strings.Contains(k3sInstallerURL, "get.k3s.io") || strings.Contains(k3sInstallerURL, "/master/") || strings.Contains(k3sInstallerURL, "/main/") {
		t.Errorf("the installer URL floats: %s", k3sInstallerURL)
	}
	for name, script := range map[string]string{
		"control plane": installControlPlaneScript(ControlPlaneOptions{TLSSAN: "10.0.0.1"}),
		"worker":        joinScript(JoinInfo{ServerURL: "https://10.0.0.1:6443", Token: "K10abc::server:def"}),
	} {
		if strings.Contains(script, "get.k3s.io") {
			t.Errorf("%s: still fetches the floating installer", name)
		}
		i, j := strings.Index(script, "sha256sum"), strings.Index(script, `sh "$tmp"`)
		if i < 0 || j < 0 || i > j || !strings.Contains(script, k3sInstallerSHA256) {
			t.Errorf("%s: the installer is not verified before it runs", name)
		}
	}
}

func TestCNIManifestIsVerifiedBeforeItIsApplied(t *testing.T) {
	snip := verifySHA256Snippet(`"$F"`, strings.Repeat("ab", 32), "manifest")
	if !strings.Contains(snip, strings.Repeat("ab", 32)) || !strings.Contains(snip, "exit 1") {
		t.Fatalf("snippet: %s", snip)
	}
	defer func() {
		if recover() == nil {
			t.Error("a non-digest was spliced into a script")
		}
	}()
	verifySHA256Snippet(`"$F"`, `x"; id; "`, "m")
}

func TestEmbeddedCNIsCarryADigestInTheirScript(t *testing.T) {
	c := DefaultKubeadmConfig()
	for _, n := range c.CNIs {
		if !sha256Re.MatchString(n.SHA256) {
			t.Errorf("%s has no pinned digest", n.Name)
		}
	}
}
