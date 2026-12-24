package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Roadmap Phase 143: scripts/verify-release.sh refuses a release whose CI evidence is missing, badly signed or made for another
// commit than the tag's. cosign, helm, curl and git are stand-ins on PATH: what is tested is what the script decides from
// their answers, not the signatures themselves.
func TestVerifyReleaseChecksTheCIEvidence(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash is not available")
	}
	for _, tool := range []string{"jq", "tar"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(tool + " is not available")
		}
	}
	script, err := filepath.Abs("../scripts/verify-release.sh")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(script)
	if err != nil {
		t.Fatal(err)
	}

	const tag = "1111111111111111111111111111111111111111"
	const other = "2222222222222222222222222222222222222222"
	const object = "3333333333333333333333333333333333333333" // an annotated tag's own object
	stubs := map[string]string{
		"helm": `case "$1" in pull) echo "Digest: sha256:abc" ;; template) echo "image: ghcr.io/o/vinaire:1.2.3" ;; esac`,
		// records each call; refuses the blob when told to
		"cosign": `echo "$*" >> "$STUB/cosign.log"; [ "$1" = verify-blob ] && [ -n "${BADSIG:-}" ] && exit 1; exit 0`,
		"curl": `out=""; url=""; while [ $# -gt 0 ]; do case "$1" in -o) out="$2"; shift ;; https://*) url="$1" ;; esac; shift; done
[ -f "$STUB/assets/${url##*/}" ] || exit 22; cp "$STUB/assets/${url##*/}" "$out"`,
		"git": `cat "$STUB/refs"`,
	}
	cases := []struct {
		name    string
		sha     string // ci-evidence/SHA
		commit  string // results.json
		refs    string
		badSig  bool
		assets  bool
		flags   []string
		want    string
		succeed bool
	}{
		{name: "the tag's commit", sha: tag, commit: tag, refs: tag + "\trefs/tags/v1.2.3\n", assets: true, want: "release 1.2.3 verified", succeed: true},
		{name: "an annotated tag", sha: tag, commit: tag, refs: object + "\trefs/tags/v1.2.3\n" + tag + "\trefs/tags/v1.2.3^{}\n", assets: true, want: "release 1.2.3 verified", succeed: true},
		{name: "another commit", sha: other, commit: other, refs: tag + "\trefs/tags/v1.2.3\n", assets: true, want: "the evidence is for commit " + other},
		{name: "results for another commit", sha: tag, commit: other, refs: tag + "\trefs/tags/v1.2.3\n", assets: true, want: "results.json: " + other},
		{name: "a bad signature", sha: tag, commit: tag, refs: tag + "\trefs/tags/v1.2.3\n", assets: true, badSig: true, want: "CI evidence"},
		{name: "no tag", sha: tag, commit: tag, refs: "", assets: true, want: "there is no tag"},
		{name: "no evidence attached", refs: tag + "\trefs/tags/v1.2.3\n", want: "has no vinaire-1.2.3-ci-evidence.tar.gz"},
		{name: "waived by the person", flags: []string{"--without-evidence"}, want: "NOT verified", succeed: true},
		{name: "an unknown flag", flags: []string{"--no-check"}, want: "usage:"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			put := func(name, body string, mode os.FileMode) {
				p := filepath.Join(dir, name)
				if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte(body), mode); err != nil {
					t.Fatal(err)
				}
			}
			for name, body := range stubs {
				put("bin/"+name, "#!/usr/bin/env bash\n"+body+"\n", 0o700)
			}
			put("verify.sh", strings.ReplaceAll(string(raw), "\r\n", "\n"), 0o600)
			put("refs", c.refs, 0o600)
			if c.assets {
				put("ci-evidence/SHA", c.sha+"\n", 0o600)
				put("ci-evidence/results.json", `{"commit":"`+c.commit+`","fullVerification":"passed"}`, 0o600)
				put("assets/vinaire-1.2.3-ci-evidence.tar.gz.sigstore.json", "{}", 0o600)
				tar := exec.Command(bash, "-c", "tar -czf assets/vinaire-1.2.3-ci-evidence.tar.gz ci-evidence")
				tar.Dir = dir
				if out, err := tar.CombinedOutput(); err != nil {
					t.Fatalf("%v\n%s", err, out)
				}
			}
			args := append([]string{"-c", `export STUB="$PWD"; PATH="$PWD/bin:$PATH" exec bash verify.sh 1.2.3 "$@"`, "bash"}, c.flags...)
			cmd := exec.Command(bash, args...)
			cmd.Dir = dir
			cmd.Env = append(os.Environ(), "REPO=o/vinaire")
			if c.badSig {
				cmd.Env = append(cmd.Env, "BADSIG=1")
			}
			out, err := cmd.CombinedOutput()
			if (err == nil) != c.succeed || !strings.Contains(string(out), c.want) {
				t.Fatalf("success=%v want %v, looking for %q:\n%s", err == nil, c.succeed, c.want, out)
			}
			if !c.succeed && strings.Contains(string(out), "release 1.2.3 verified") {
				t.Fatalf("a refused release was called verified:\n%s", out)
			}
			if c.succeed && c.assets {
				log, err := os.ReadFile(filepath.Join(dir, "cosign.log"))
				if err != nil {
					t.Fatal(err)
				}
				for _, want := range []string{"verify-blob vinaire-1.2.3-ci-evidence.tar.gz --bundle", `release\.yml@refs/`} {
					if !strings.Contains(string(log), want) {
						t.Errorf("cosign was not asked for %q:\n%s", want, log)
					}
				}
			}
		})
	}
}
