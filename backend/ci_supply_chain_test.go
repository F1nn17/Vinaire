package main

import (
	"archive/tar"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Roadmap Phase 137: the CI checks and release evidence that a quiet edit must not be able to drop.

func readRepoFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile("../" + path)
	if err != nil {
		t.Fatal(err)
	}
	return strings.ReplaceAll(string(b), "\r\n", "\n")
}

func TestCoverageGateIsWiredIn(t *testing.T) {
	ci := readRepoFile(t, ".github/workflows/ci.yml")
	for _, want := range []string{"coverage.mjs go ", "coverage.mjs frontend ", "coverage.mjs screens ", "npm run test:screens-coverage", "-coverprofile=", "npm run test:coverage", "name: coverage\n"} {
		if !strings.Contains(ci, want) {
			t.Errorf("ci.yml lacks %q", want)
		}
	}
	var baseline struct {
		Go, Frontend, Screens float64
		GoPackages            map[string]float64
	}
	if err := json.Unmarshal([]byte(readRepoFile(t, ".github/coverage-baseline.json")), &baseline); err != nil {
		t.Fatal(err)
	}
	if baseline.Go <= 0 || baseline.Frontend <= 0 || baseline.Screens <= 0 {
		t.Errorf("the coverage baseline must hold the three numbers: %+v", baseline)
	}
	for _, pkg := range []string{"internal/api", "internal/api/backups", "internal/api/catalog", "internal/api/clusteradmin", "internal/api/machine", "internal/api/signin", "internal/authn", "internal/clusters", "internal/gitops", "internal/oidcbroker", "internal/stream"} {
		if baseline.GoPackages[pkg] <= 0 {
			t.Errorf("no coverage minimum for %s (a loss there could be paid for elsewhere)", pkg)
		}
	}
	if !strings.Contains(readRepoFile(t, "frontend/scripts/coverage.mjs"), "TOLERANCE = 0.5;") {
		t.Error("coverage may fall by at most 0.5 points")
	}
}

// Roadmap Phase 177: the documented Redis ACL line stays checked on Redis 7.0 and 7.4.
func TestRedisACLLineIsRunInCI(t *testing.T) {
	ci := readRepoFile(t, ".github/workflows/ci.yml")
	for _, want := range []string{"\n  redis-acl:\n", `redis: "7.0.`, `redis: "7.4.`, `REDIS_TEST_ACL: "1"`, "./internal/redisstore/"} {
		if !strings.Contains(ci, want) {
			t.Errorf("ci.yml lacks %q", want)
		}
	}
}

func TestMutationThresholdsCoverTheSecurityPackages(t *testing.T) {
	workflow := readRepoFile(t, ".github/workflows/mutation.yml")
	thresholds := readRepoFile(t, ".github/mutation-thresholds.env")
	if !strings.Contains(workflow, "pkg: [authn, oidcbroker, stream, provision]") || !strings.Contains(workflow, "--threshold-efficacy") || !strings.Contains(workflow, "cron:") {
		t.Error("mutation.yml must run the four packages weekly against their thresholds")
	}
	for _, pkg := range []string{"AUTHN", "OIDCBROKER", "STREAM", "PROVISION"} {
		if !regexp.MustCompile(`(?m)^MUTATION_MIN_` + pkg + `=[1-9][0-9]?(\.[0-9]+)?$`).MatchString(thresholds) {
			t.Errorf("no threshold for %s", pkg)
		}
	}
}

func TestReleaseCarriesSignedCIEvidence(t *testing.T) {
	text := readRepoFile(t, ".github/workflows/release.yml")
	image := strings.Index(text, "\n  image:")
	if image < 0 {
		t.Fatal("no image job")
	}
	gate, publish := text[:image], text[image:]
	if !strings.Contains(gate, `ci-evidence.sh "$GITHUB_SHA"`) {
		t.Error("the gate must collect the evidence, before anything is built")
	}
	sign := strings.Index(publish, "cosign sign-blob --yes --bundle")
	verify := strings.Index(publish, "cosign verify-blob")
	release := strings.Index(publish, "gh release create")
	if sign < 0 || verify < sign || release < verify {
		t.Error("the evidence must be signed, then verified, then released")
	}
	if n := strings.Count(publish, `"vinaire-${VERSION}-ci-evidence.tar.gz.sigstore.json"`); n != 2 {
		t.Errorf("both `gh release create` calls must attach the signature, found %d", n)
	}
}

// .github/scripts/ci-evidence.sh on fixtures: an archive only when every required job succeeded and the coverage is there.
func TestCIEvidenceScript(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash is not available")
	}
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("jq is not available")
	}
	const sha = "0123456789abcdef0123456789abcdef01234567"
	run := func(id int, wf, event, conclusion string) map[string]any {
		return map[string]any{"id": id, "head_sha": sha, "event": event, "conclusion": conclusion, "path": ".github/workflows/" + wf,
			"created_at": "2026-12-24T10:00:00Z", "html_url": fmt.Sprintf("https://example.test/%d", id)}
	}
	good := []map[string]any{run(1, "ci.yml", "push", "success"), run(2, "security.yml", "push", "success"), run(3, "ci.yml", "workflow_dispatch", "success")}
	cases := []struct {
		name     string
		runs     []map[string]any
		badJob   string // conclusion of a second job of run 2
		coverage bool
		full     string
		want     string // "" = an archive
	}{
		{"everything green", good, "skipped", true, "", ""},
		{"a required job cancelled", good, "cancelled", true, "", "did not succeed"},
		{"no security run", []map[string]any{good[0], good[2]}, "skipped", true, "", "no push run of security.yml"},
		{"the security run failed", []map[string]any{good[0], run(2, "security.yml", "push", "failure"), good[2]}, "skipped", true, "", "did not succeed"},
		{"no full verification", good[:2], "skipped", true, "", "no workflow_dispatch run"},
		{"full verification waived", good[:2], "skipped", true, "skipped", ""},
		{"no coverage", good, "skipped", false, "", "no coverage"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			write := func(name string, v any) {
				raw, _ := json.Marshal(v)
				if err := os.WriteFile(filepath.Join(dir, name), raw, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			write("runs.json", c.runs)
			for id := 1; id <= 3; id++ {
				jobs := []map[string]any{{"name": "a job", "conclusion": "success"}}
				if id == 2 {
					jobs = append(jobs, map[string]any{"name": "another", "conclusion": c.badJob})
				}
				write(fmt.Sprintf("jobs-%d.json", id), jobs)
			}
			if c.coverage {
				write("coverage.txt", "go coverage: 1%")
			}
			// relative paths: a Windows path with a drive letter would read as a remote host to tar
			script, err := filepath.Abs("../.github/scripts/ci-evidence.sh")
			if err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(bash, filepath.ToSlash(script), sha, "out.tar.gz")
			cmd.Dir = dir
			cmd.Env = append(os.Environ(), "EVIDENCE_FIXTURE_DIR=.", "EVIDENCE_REPO=o/r", "FULL_VERIFICATION="+c.full)
			out, err := cmd.CombinedOutput()
			if c.want != "" {
				if err == nil || !strings.Contains(string(out), c.want) {
					t.Fatalf("expected a refusal with %q: %v\n%s", c.want, err, out)
				}
				if _, err := os.Stat(filepath.Join(dir, "out.tar.gz")); err == nil {
					t.Fatal("a refused release still got an archive")
				}
				return
			}
			if err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			f, err := os.Open(filepath.Join(dir, "out.tar.gz"))
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			gz, err := gzip.NewReader(f)
			if err != nil {
				t.Fatal(err)
			}
			files := map[string]string{}
			for tr := tar.NewReader(gz); ; {
				h, err := tr.Next()
				if err == io.EOF {
					break
				}
				if err != nil {
					t.Fatal(err)
				}
				b, _ := io.ReadAll(tr)
				files[h.Name] = string(b)
			}
			if strings.TrimSpace(files["ci-evidence/SHA"]) != sha || files["ci-evidence/coverage.txt"] == "" ||
				!strings.Contains(files["ci-evidence/results.json"], `"a job"`) {
				t.Fatalf("the archive is incomplete: %v", files)
			}
		})
	}
}

// The example admission policy admits what the Release workflow signs, and nothing else signed in this repository.
func TestImagePolicyNamesTheReleaseWorkflowExactly(t *testing.T) {
	policy := readRepoFile(t, "deploy/policy/kyverno-vinaire-image.yaml")
	m := regexp.MustCompile(`subjectRegExp: '(.+)'`).FindStringSubmatch(policy)
	if m == nil {
		t.Fatal("no subjectRegExp")
	}
	id := regexp.MustCompile(m[1])
	const base = "https://github.com/F1nn17/Vinaire/.github/workflows/"
	for _, ok := range []string{"release.yml@refs/heads/main", "release.yml@refs/tags/v1.9.0", "release.yml@refs/tags/v2.0.0-rc.1"} {
		if !id.MatchString(base + ok) {
			t.Errorf("a real release is refused: %s", ok)
		}
	}
	for _, bad := range []string{base + "ci.yml@refs/heads/main", base + "release.yml@refs/heads/feature", base + "release.yml@refs/pull/1/merge",
		"https://github.com/evil/Vinaire/.github/workflows/release.yml@refs/heads/main", "x" + base + "release.yml@refs/heads/main"} {
		if id.MatchString(bad) {
			t.Errorf("another signer is admitted: %s", bad)
		}
	}
	for _, want := range []string{"validationActions: [Deny]", "failurePolicy: Fail", "issuer: https://token.actions.githubusercontent.com", "verifyImageSignatures("} {
		if !strings.Contains(policy, want) {
			t.Errorf("the policy lacks %q", want)
		}
	}
}
