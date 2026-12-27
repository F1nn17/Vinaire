package main

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// Roadmap Phase 36: properties that a grep can enforce, enforced on every build.
// Each rule scans the non-test Go sources and fails with the offending line, so a
// future change that quietly weakens one has to do so in the open — by editing the
// rule, in a diff a reviewer will see.

func goSources(t *testing.T) map[string][]string {
	t.Helper()
	out := map[string][]string{}
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && (d.Name() == "integration" || d.Name() == "vendor") {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		out[filepath.ToSlash(path)] = strings.Split(string(data), "\n")
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(out) < 20 {
		t.Fatalf("only %d source files found — the walk isn't covering the code base", len(out))
	}
	return out
}

// code returns the line without its // comment, so a comment that mentions a
// forbidden name (like this package's own explanations) doesn't count as a use.
func code(line string) string {
	if i := strings.Index(line, "//"); i >= 0 {
		return line[:i]
	}
	return line
}

// SSH host keys are always verified against a fingerprint the user confirmed.
func TestNoInsecureIgnoreHostKey(t *testing.T) {
	for file, lines := range goSources(t) {
		for n, l := range lines {
			if strings.Contains(code(l), "InsecureIgnoreHostKey") {
				t.Errorf("%s:%d uses ssh.InsecureIgnoreHostKey — host keys must be pinned: %s", file, n+1, strings.TrimSpace(l))
			}
		}
	}
}

// Skipping TLS verification is allowed in exactly two places, each with a reason.
func TestInsecureSkipVerifyOnlyWhereReviewed(t *testing.T) {
	allowed := map[string]string{
		"internal/api/portforward.go":   "pods serve self-signed certificates; the connection is a tunnel through the Kubernetes API, not the open network",
		"internal/clusters/discover.go": "an identity probe of a local cluster: nothing is sent to it or trusted from it",
		"internal/clusters/store.go":    "a cluster added without a CA certificate is verified against the system roots; verification is skipped only behind the operator's CLUSTER_ALLOW_INSECURE_TLS=true (TestStoredClusterWithoutCAIsVerified)",
	}
	for file, lines := range goSources(t) {
		for n, l := range lines {
			if strings.Contains(code(l), "InsecureSkipVerify") || regexp.MustCompile(`Insecure:\s*true`).MatchString(code(l)) {
				if _, ok := allowed[file]; !ok {
					t.Errorf("%s:%d disables TLS verification and isn't on the reviewed list: %s", file, n+1, strings.TrimSpace(l))
				}
			}
		}
	}
}

// A WebSocket upgrader that accepts every origin lets any website open a socket
// with the user's cookie.
func TestNoPermissiveCheckOrigin(t *testing.T) {
	permissive := regexp.MustCompile(`CheckOrigin:\s*func\([^)]*\)\s*bool\s*\{\s*return true`)
	for file, lines := range goSources(t) {
		joined := strings.Join(lines, "\n")
		if permissive.MatchString(joined) {
			t.Errorf("%s has a WebSocket CheckOrigin that returns true", file)
		}
	}
}

// Responses are never given a wildcard CORS origin by hand (the cors middleware,
// fed an explicit allow-list, is the only thing that sets them).
func TestNoWildcardCORSHeaders(t *testing.T) {
	for file, lines := range goSources(t) {
		for n, l := range lines {
			c := code(l)
			if strings.Contains(c, "Access-Control-Allow-Origin") && strings.Contains(c, `"*"`) {
				t.Errorf("%s:%d sets a wildcard CORS origin: %s", file, n+1, strings.TrimSpace(l))
			}
		}
	}
}

// Nothing builds a shell command line out of strings: user-influenced values
// reach a remote shell only through the provisioning package's validated,
// single-quoted templates (which are covered by their own tests).
func TestNoLocalShellExecution(t *testing.T) {
	shell := regexp.MustCompile(`exec\.Command(Context)?\([^)]*"(sh|bash|cmd|powershell)"`)
	for file, lines := range goSources(t) {
		for n, l := range lines {
			if shell.MatchString(code(l)) {
				t.Errorf("%s:%d runs a local shell: %s", file, n+1, strings.TrimSpace(l))
			}
		}
	}
}

// Roadmap Phase 50: every handler that reads a request body bounds it first, so no
// request can make Vinaire buffer an unbounded amount of memory.
func TestEveryRequestBodyIsSizeLimited(t *testing.T) {
	for file, lines := range goSources(t) {
		if !strings.HasPrefix(file, "internal/api/") && !strings.HasPrefix(file, "internal/stream/") && !strings.HasPrefix(file, "internal/authn/") {
			continue
		}
		for n, l := range lines {
			c := code(l)
			if !strings.Contains(c, "r.Body") && !strings.Contains(c, "req.Body") {
				continue
			}
			if strings.Contains(c, "MaxBytesReader") || strings.Contains(c, "Body.Close") {
				continue
			}
			t.Errorf("%s:%d reads a request body without http.MaxBytesReader: %s", file, n+1, strings.TrimSpace(l))
		}
	}
}

// Roadmap Phase 61: the API server authorizes a service proxy by the name
// "scheme:service:port" — which is how Vinaire always calls it (ProxyGet("http", name, port)) —
// not by the bare Service name. A role listing bare names grants nothing: Prometheus and Loki
// answered "forbidden" to a viewer who had, on paper, the right to reach them.
func TestServiceProxyRulesNameSchemeServicePort(t *testing.T) {
	for _, file := range []string{"../charts/vinaire/templates/_helpers.tpl", "../docs/agents/clusterrole-example.md"} {
		checked := 0
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(string(data), "\n")
		for i, line := range lines {
			if !strings.Contains(line, `"services/proxy"`) {
				continue
			}
			// the rule's resourceNames line is within the next few lines (or just before)
			for j := i - 2; j <= i+3 && j < len(lines); j++ {
				if j < 0 || !strings.Contains(lines[j], "resourceNames:") {
					continue
				}
				for _, name := range regexp.MustCompile(`"([^"]+)"`).FindAllStringSubmatch(lines[j], -1) {
					checked++
					if !regexp.MustCompile(`^https?:[a-z0-9.-]+:[0-9]+$`).MatchString(name[1]) {
						t.Errorf("%s:%d: services/proxy resourceName %q must be scheme:service:port", file, j+1, name[1])
					}
				}
			}
		}
		if checked == 0 {
			t.Errorf("%s: no services/proxy resourceNames found - has the role moved?", file)
		}
	}
}

// Roadmap Phase 92: a template can't read values.yaml, so the chart keeps an exact copy, files/defaults.yaml, from
// which "vinaire.defaults" fills in the keys an older release (helm upgrade --reuse-values) doesn't have. A copy that
// drifts would fill in stale defaults.
func TestChartDefaultsFileIsACopyOfValuesYaml(t *testing.T) {
	norm := func(path string) string {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return strings.ReplaceAll(string(b), "\r\n", "\n")
	}
	if norm("../charts/vinaire/values.yaml") != norm("../charts/vinaire/files/defaults.yaml") {
		t.Fatal("charts/vinaire/files/defaults.yaml differs from values.yaml — copy it: cp charts/vinaire/values.yaml charts/vinaire/files/defaults.yaml")
	}
}

// Every chart template must start by filling in the defaults (the first line), or a key missing from an old
// release's values fails that template alone.
func TestEveryChartTemplateFillsInTheDefaultsFirst(t *testing.T) {
	files, err := filepath.Glob("../charts/vinaire/templates/*")
	if err != nil || len(files) == 0 {
		t.Fatalf("no templates found: %v", err)
	}
	for _, f := range files {
		if strings.HasSuffix(f, "_helpers.tpl") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		first := strings.SplitN(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n", 2)[0]
		if !strings.Contains(first, `include "vinaire.defaults" .`) {
			t.Errorf("%s: the first line must be {{- $_ := include \"vinaire.defaults\" . -}}", f)
		}
	}
}

// Roadmap Phase 97: CI runs only what was reviewed. A workflow must not pipe a download into a shell, fetch an
// install script from a moving branch, or install a tool at "latest" — versions (and, for downloaded binaries, sha256)
// live in .github/tool-versions.env and are installed by .github/scripts/install-tools.sh.
func TestWorkflowsInstallNothingUnpinned(t *testing.T) {
	files, err := filepath.Glob("../.github/workflows/*.yml")
	if err != nil || len(files) == 0 {
		t.Fatalf("no workflows found: %v", err)
	}
	banned := []struct {
		re  *regexp.Regexp
		why string
	}{
		{regexp.MustCompile(`\|\s*(sudo\s+)?(ba)?sh\b`), "pipes a download into a shell"},
		{regexp.MustCompile(`@latest\b`), "installs a tool at @latest"},
		{regexp.MustCompile(`raw\.githubusercontent\.com/[^/\s]+/[^/\s]+/(main|master|HEAD)/`), "fetches a file from a moving branch"},
		{regexp.MustCompile(`get-helm-3`), "uses the unpinned Helm install script"},
		{regexp.MustCompile(`\bnpm\s+install\b`), "uses npm install (it rewrites the lockfile) - use npm ci"},
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n") {
			code := strings.TrimSpace(line)
			if strings.HasPrefix(code, "#") {
				continue
			}
			for _, r := range banned {
				if r.re.MatchString(line) {
					t.Errorf("%s:%d %s: %s", filepath.Base(f), i+1, r.why, code)
				}
			}
		}
	}
}

// Roadmap Phase 116: the Helm CLI comes from .github/scripts/install-tools.sh (pinned version, sha256-checked), not from
// whatever the runner image happens to carry. A job that runs `helm <command>` must install it in the same job.
func TestWorkflowJobsThatUseHelmInstallThePinnedOne(t *testing.T) {
	files, err := filepath.Glob("../.github/workflows/*.yml")
	if err != nil || len(files) == 0 {
		t.Fatalf("no workflows found: %v", err)
	}
	jobStart := regexp.MustCompile(`^  ([A-Za-z0-9_-]+):\s*$`)
	helmUse := regexp.MustCompile(`(^|[\s;(&|])helm\s+(lint|template|install|upgrade|status|package|push|registry|version|repo|pull|show)\b`)
	installsHelm := regexp.MustCompile(`install-tools\.sh\b.*\bhelm\b`)
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		inJobs, job := false, ""
		uses := map[string]string{} // job -> first line that runs helm
		installs := map[string]bool{}
		for i, line := range strings.Split(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n") {
			if strings.HasPrefix(line, "jobs:") {
				inJobs = true
				continue
			}
			if !inJobs {
				continue
			}
			if m := jobStart.FindStringSubmatch(line); m != nil {
				job = m[1]
				continue
			}
			if strings.HasPrefix(strings.TrimSpace(line), "#") {
				continue
			}
			if installsHelm.MatchString(line) {
				installs[job] = true
			}
			if helmUse.MatchString(line) && uses[job] == "" {
				uses[job] = fmt.Sprintf("%d: %s", i+1, strings.TrimSpace(line))
			}
		}
		for j, where := range uses {
			if !installs[j] {
				t.Errorf("%s: job %q runs helm (line %s) without `.github/scripts/install-tools.sh ... helm`", filepath.Base(f), j, where)
			}
		}
	}
}

// Roadmap Phase 116: a release is signed with the workflow's identity, so the workflow checks first that the commit is on main
// and that Security and CI passed for exactly that commit, and the job that publishes depends on that gate. The image is scanned
// (Trivy) before it is pushed. There is no input that skips the gate.
func TestReleaseWorkflowIsGatedAndScansBeforePush(t *testing.T) {
	b, err := os.ReadFile("../.github/workflows/release.yml")
	if err != nil {
		t.Fatal(err)
	}
	text := strings.ReplaceAll(string(b), "\r\n", "\n")
	gate := strings.Index(text, "\n  gate:")
	image := strings.Index(text, "\n  image:")
	if gate < 0 || image < 0 || gate > image {
		t.Fatal("release.yml: the `gate` job must exist and come before the publishing `image` job")
	}
	gateJob, imageJob := text[gate:image], text[image:]
	for _, want := range []string{
		"git merge-base --is-ancestor \"$GITHUB_SHA\" origin/main",
		"actions/runs?head_sha=$GITHUB_SHA",
		"security.yml", "ci.yml",
		`"$conclusion" != "success"`,
		"fetch-depth: 0",
		"actions: read",
	} {
		if !strings.Contains(gateJob, want) {
			t.Errorf("release.yml gate job lacks %q", want)
		}
	}
	if !regexp.MustCompile(`(?m)^    needs:\s*\[?\s*gate\b`).MatchString(imageJob) {
		t.Error("release.yml: the `image` job must have `needs: gate`")
	}
	if strings.Contains(text, "skip_gate") || strings.Contains(text, "skip-gate") {
		t.Error("release.yml: the gate must not have a bypass input")
	}
	scan := strings.Index(imageJob, "aquasecurity/trivy-action@")
	push := strings.Index(imageJob, "docker push ")
	if scan < 0 || push < 0 || scan > push {
		t.Error("release.yml: the image must be scanned with Trivy before the step that pushes it")
	}
	if i := strings.Index(imageJob, "ignore-unfixed: true"); i < 0 || !strings.Contains(imageJob, `exit-code: "1"`) {
		t.Error("release.yml: the Trivy scan must fail the release (exit-code 1)")
	}

	// Roadmap Phase 117 (VAI-08): full verification of the exact commit, on by default; the escape is an explicit, logged input.
	for _, want := range []string{
		"verify-gate.sh \"$GITHUB_SHA\"",
		"fullVerification",
		"::warning::fullVerification=false",
	} {
		if !strings.Contains(gateJob, want) {
			t.Errorf("release.yml gate job lacks %q", want)
		}
	}
	if !regexp.MustCompile(`(?s)fullVerification:\s*\n(\s+\w+:.*\n)*?\s+default: true\s*\n\s+type: boolean`).MatchString(text[:gate]) {
		t.Error("release.yml: the fullVerification input must be a boolean that defaults to true")
	}
	if !strings.Contains(imageJob, "needs.gate.outputs.fullVerification") || !strings.Contains(imageJob, "Published without full verification") {
		t.Error("release.yml: a release published without full verification must say so in its notes")
	}

	// Build once: scanned image == pushed image. No second build step (`push: true`) and one digest used by sign, attest, verify.
	if strings.Contains(imageJob, "push: true") {
		t.Error("release.yml: the image must not be built a second time with push: true - scan and push the same local image")
	}
	if n := strings.Count(imageJob, "docker/build-push-action@"); n != 1 {
		t.Errorf("release.yml: the image must be built exactly once, found %d build steps", n)
	}
	if strings.Contains(imageJob, "steps.build.outputs.digest") {
		t.Error("release.yml: the digest must come from the push step, resolved once")
	}
	for _, want := range []string{
		`cosign sign --yes "$IMAGE@$IMAGE_DIGEST"`,
		`cosign attest --yes --type cyclonedx --predicate vinaire-sbom.cdx.json "$IMAGE@$IMAGE_DIGEST"`,
		`cosign verify "$IMAGE@$IMAGE_DIGEST"`,
		`cosign verify-attestation "$IMAGE@$IMAGE_DIGEST" --type cyclonedx`,
		"--certificate-identity",
		"--certificate-oidc-issuer",
		"GITHUB_WORKFLOW_REF",
	} {
		if !strings.Contains(imageJob, want) {
			t.Errorf("release.yml image job lacks %q", want)
		}
	}
	if strings.Contains(imageJob, "certificate-identity-regexp") {
		t.Error("release.yml: cosign verify must pin the identity exactly, not by regexp")
	}
	if v, a := strings.Index(imageJob, `cosign verify "$IMAGE@`), strings.Index(imageJob, "gh release create"); v < 0 || a < 0 || v > a {
		t.Error("release.yml: the image must be verified before the GitHub Release (and the tag) is created")
	}
}

// Roadmap Phase 117: the CI workflow can be run by hand on a commit and ends with the one job the release gate looks for. That
// job must need exactly the expensive jobs and the guard, run always on a manual run, and fail unless all succeeded.
func TestCIFullVerificationWorkflow(t *testing.T) {
	b, err := os.ReadFile("../.github/workflows/ci.yml")
	if err != nil {
		t.Fatal(err)
	}
	text := strings.ReplaceAll(string(b), "\r\n", "\n")
	for _, want := range []string{
		"workflow_dispatch:",
		"name: Full verification passed",
		"needs: [guard, integration, keycloak-e2e, chart-upgrade, ha-chaos, ha-keycloak, ha-redis, keycloak-groups, oidc-groups, node-terminal]",
		`!= "success"`,
		"git merge-base --is-ancestor \"$INPUT_SHA\" origin/main",
		`"$INPUT_SHA" != "$GITHUB_SHA"`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("ci.yml lacks %q", want)
		}
	}
	// the heavy jobs run on pull requests and on a manual run - never on a push
	for _, job := range []string{"integration", "keycloak-e2e", "ha-chaos", "ha-keycloak", "ha-redis", "keycloak-groups", "oidc-groups", "chart-upgrade", "node-terminal"} {
		i := strings.Index(text, "\n  "+job+":")
		if i < 0 {
			t.Errorf("ci.yml: job %s is missing", job)
			continue
		}
		rest := text[i+1:]
		if j := regexp.MustCompile(`\n  [a-z-]+:\n`).FindStringIndex(rest[1:]); j != nil {
			rest = rest[:j[0]+1]
		}
		if !strings.Contains(rest, "needs: guard") || !strings.Contains(rest, "github.event_name == 'pull_request'") || !strings.Contains(rest, "github.event_name == 'workflow_dispatch'") {
			t.Errorf("ci.yml: job %s must need guard and run on pull_request and workflow_dispatch only", job)
		}
	}
}

// The decision of the release gate about full verification (.github/scripts/verify-gate.sh), run on fixture JSON: only a completed,
// successful, manual run of ci.yml for EXACTLY this commit whose "Full verification passed" job succeeded passes.
func TestVerifyGateScriptDecisions(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash is not available")
	}
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("jq is not available")
	}
	const sha = "0123456789abcdef0123456789abcdef01234567"
	const other = "fedcba9876543210fedcba9876543210fedcba98"
	run := func(id int, head, event, status, conclusion, created string) map[string]any {
		var c any = conclusion
		if conclusion == "" {
			c = nil
		}
		return map[string]any{"id": id, "head_sha": head, "event": event, "status": status, "conclusion": c,
			"created_at": created, "path": ".github/workflows/ci.yml", "html_url": fmt.Sprintf("https://example.test/runs/%d", id)}
	}
	job := func(runID int, name, status, conclusion string) map[string]any {
		return map[string]any{"run_id": runID, "name": name, "status": status, "conclusion": conclusion}
	}
	const summary = "Full verification passed"
	cases := []struct {
		name    string
		runs    []map[string]any
		jobs    []map[string]any
		pass    bool
		timeout bool
		msg     string
	}{
		{"success", []map[string]any{run(1, sha, "workflow_dispatch", "completed", "success", "2026-12-11T10:00:00Z")},
			[]map[string]any{job(1, summary, "completed", "success"), job(1, "other", "completed", "skipped")}, true, false, ""},
		{"no run at all", nil, nil, false, false, "no full-verification run"},
		{"run of another commit", []map[string]any{run(1, other, "workflow_dispatch", "completed", "success", "2026-12-11T10:00:00Z")},
			[]map[string]any{job(1, summary, "completed", "success")}, false, false, "no full-verification run"},
		{"only a push run (heavy jobs skipped)", []map[string]any{run(1, sha, "push", "completed", "success", "2026-12-11T10:00:00Z")},
			[]map[string]any{job(1, summary, "completed", "success")}, false, false, "no full-verification run"},
		{"run failed", []map[string]any{run(1, sha, "workflow_dispatch", "completed", "failure", "2026-12-11T10:00:00Z")},
			[]map[string]any{job(1, summary, "completed", "failure")}, false, false, "concluded 'failure'"},
		{"run cancelled", []map[string]any{run(1, sha, "workflow_dispatch", "completed", "cancelled", "2026-12-11T10:00:00Z")},
			[]map[string]any{job(1, summary, "completed", "cancelled")}, false, false, "concluded 'cancelled'"},
		{"run skipped", []map[string]any{run(1, sha, "workflow_dispatch", "completed", "skipped", "2026-12-11T10:00:00Z")},
			nil, false, false, "concluded 'skipped'"},
		{"run green but the summary job skipped", []map[string]any{run(1, sha, "workflow_dispatch", "completed", "success", "2026-12-11T10:00:00Z")},
			[]map[string]any{job(1, summary, "completed", "skipped")}, false, false, "completed/skipped"},
		{"run green but no summary job", []map[string]any{run(1, sha, "workflow_dispatch", "completed", "success", "2026-12-11T10:00:00Z")},
			[]map[string]any{job(1, "Backend (Go)", "completed", "success")}, false, false, "has no job named"},
		{"the summary job belongs to another run", []map[string]any{run(1, sha, "workflow_dispatch", "completed", "success", "2026-12-11T10:00:00Z")},
			[]map[string]any{job(2, summary, "completed", "success")}, false, false, "has no job named"},
		{"the newest run failed after an older success", []map[string]any{
			run(1, sha, "workflow_dispatch", "completed", "success", "2026-12-11T10:00:00Z"),
			run(2, sha, "workflow_dispatch", "completed", "failure", "2026-12-11T11:00:00Z")},
			[]map[string]any{job(1, summary, "completed", "success")}, false, false, "concluded 'failure'"},
		{"in progress: waits, then times out", []map[string]any{run(1, sha, "workflow_dispatch", "in_progress", "", "2026-12-11T10:00:00Z")},
			nil, false, true, "did not finish within"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			for f, v := range map[string]any{"runs.json": c.runs, "jobs.json": c.jobs} {
				raw, _ := json.Marshal(v)
				if string(raw) == "null" {
					raw = []byte("[]")
				}
				if err := os.WriteFile(filepath.Join(dir, f), raw, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			cmd := exec.Command(bash, "../.github/scripts/verify-gate.sh", sha)
			cmd.Env = append(os.Environ(), "GATE_FIXTURE_DIR="+dir, "GATE_TIMEOUT_SECONDS=2", "GATE_POLL_SECONDS=1", "GATE_REPO=o/r")
			start := time.Now()
			out, err := cmd.CombinedOutput()
			if c.pass {
				if err != nil {
					t.Fatalf("expected the gate to pass: %v\n%s", err, out)
				}
				return
			}
			if err == nil {
				t.Fatalf("expected the gate to fail:\n%s", out)
			}
			if !strings.Contains(string(out), c.msg) {
				t.Errorf("message lacks %q:\n%s", c.msg, out)
			}
			// The script's deadline is in whole seconds (date +%s), so a 2 s limit can end after 1.0x s when the clock ticks
			// between the two reads. What matters is that it polled at least once instead of failing at once.
			if c.timeout && time.Since(start) < time.Second {
				t.Errorf("an in-progress run must be waited for, but it failed after %v", time.Since(start))
			}
		})
	}
	t.Run("a sha that is not 40 hex characters", func(t *testing.T) {
		out, err := exec.Command(bash, "../.github/scripts/verify-gate.sh", "main").CombinedOutput()
		if err == nil {
			t.Fatalf("expected a refusal:\n%s", out)
		}
	})
}

// Supply chain: every `uses:` of a workflow is pinned to a full commit SHA (a tag can be moved, a SHA cannot), and every workflow
// declares top-level `permissions:` so a job gets only what it names (least privilege). Dependabot (github-actions) proposes the
// bumps. A local action (`./...`) is the repository's own code and is exempt.
func TestWorkflowActionsArePinnedByCommitAndLeastPrivilege(t *testing.T) {
	files, err := filepath.Glob("../.github/workflows/*.yml")
	if err != nil || len(files) == 0 {
		t.Fatalf("no workflows found: %v", err)
	}
	uses := regexp.MustCompile(`^\s*(?:-\s*)?uses:\s*(\S+)`)
	pinned := regexp.MustCompile(`^[^@\s]+@[0-9a-f]{40}$`)
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		text := strings.ReplaceAll(string(b), "\r\n", "\n")
		if !regexp.MustCompile(`(?m)^permissions:`).MatchString(text) {
			t.Errorf("%s: no top-level permissions: block (least privilege)", filepath.Base(f))
		}
		for i, line := range strings.Split(text, "\n") {
			m := uses.FindStringSubmatch(line)
			if m == nil || strings.HasPrefix(m[1], "./") {
				continue
			}
			if !pinned.MatchString(m[1]) {
				t.Errorf("%s:%d action is not pinned to a commit SHA: %s", filepath.Base(f), i+1, strings.TrimSpace(line))
			}
		}
	}
}

// The versions the installer script reads must all be there, and a downloaded binary must have its hash.
func TestToolVersionsFileHasWhatTheInstallerNeeds(t *testing.T) {
	b, err := os.ReadFile("../.github/tool-versions.env")
	if err != nil {
		t.Fatal(err)
	}
	text := strings.ReplaceAll(string(b), "\r\n", "\n")
	for _, key := range []string{"K3D_VERSION", "HELM_VERSION", "GOVULNCHECK_VERSION", "GOSEC_VERSION"} {
		if !regexp.MustCompile(`(?m)^` + key + `=[0-9]+\.[0-9]+\.[0-9]+$`).MatchString(text) {
			t.Errorf("%s is missing or isn't a plain version", key)
		}
	}
	for _, key := range []string{"K3D_SHA256_LINUX_AMD64", "HELM_SHA256_LINUX_AMD64"} {
		if !regexp.MustCompile(`(?m)^` + key + `=[0-9a-f]{64}$`).MatchString(text) {
			t.Errorf("%s is missing or isn't a sha256", key)
		}
	}
}

// The Helm CLI that CI installs is the version of the SDK Vinaire renders charts with, so both render the same way. The
// comment in tool-versions.env promises it; a dependency bump of go.mod alone would otherwise break the promise silently.
func TestHelmCLIMatchesTheSDK(t *testing.T) {
	versionIn := func(path, pattern string) string {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		m := regexp.MustCompile(pattern).FindStringSubmatch(strings.ReplaceAll(string(b), "\r\n", "\n"))
		if m == nil {
			t.Fatalf("no Helm version found in %s", path)
		}
		return m[1]
	}
	cli := versionIn("../.github/tool-versions.env", `(?m)^HELM_VERSION=(\S+)$`)
	sdk := versionIn("go.mod", `(?m)^\s*helm\.sh/helm/v3 v(\S+)`)
	if cli != sdk {
		t.Errorf("HELM_VERSION in .github/tool-versions.env is %s, helm.sh/helm/v3 in backend/go.mod is %s: update the version and its sha256", cli, sdk)
	}
}

// "Who is this" is Session.OwnerKey (issuer + subject, or the pasted token), never a user name: two people can share a
// preferred_username under different realms. A name may be shown and audited, but not used as a map key or an identity
// (Roadmap Phase 101).
func TestAUserNameIsNeverUsedAsAKeyOrAnIdentity(t *testing.T) {
	bad := regexp.MustCompile(`\[\s*\w+\.Username\s*\]|(identity|owner|key)\w*\s*:?=\s*\w+\.Username\b`)
	for path, lines := range goSources(t) {
		for i, line := range lines {
			if c := code(line); bad.MatchString(c) {
				t.Errorf("%s:%d uses a user name as a key or identity: %s", path, i+1, strings.TrimSpace(c))
			}
		}
	}
}

// A forwarded header is believed only through internal/trustedproxy (Roadmap Phases 96 and 102). These files read one for a
// reason that was reviewed: the private-network password guard (it asks of every hop, and is a guard against a mistake),
// the message that names the address to list, and HSTS (harmless over http).
func TestForwardedHeadersAreReadOnlyThroughTheTrustedProxyList(t *testing.T) {
	reviewed := map[string]bool{
		"internal/api/signin/keycloak.go": true, "internal/api/transport.go": true, "security_headers.go": true,
	}
	read := regexp.MustCompile(`Header\.(Get|Values)\(\s*"X-Forwarded-(For|Proto)"`)
	for path, lines := range goSources(t) {
		if strings.HasPrefix(path, "internal/trustedproxy/") || reviewed[path] {
			continue
		}
		for i, line := range lines {
			if read.MatchString(code(line)) {
				t.Errorf("%s:%d reads a forwarded header directly — use trustedproxy.Set", path, i+1)
			}
		}
	}
}

// A file that is not gofmt-formatted must fail the build (audit VNR-15): the
// backend job of ci.yml has to run gofmt -l and fail on any output.
func TestCIChecksGofmt(t *testing.T) {
	data, err := os.ReadFile("../.github/workflows/ci.yml")
	if err != nil {
		t.Fatal(err)
	}
	text := strings.ReplaceAll(string(data), "\r\n", "\n")
	if !strings.Contains(text, "gofmt -l .") || !strings.Contains(text, "exit 1") {
		t.Fatal("ci.yml must run `gofmt -l .` in the backend job and fail when it lists a file")
	}
}

// Roadmap Phase 121 and 140: a client built from the in-cluster configuration without internal/kubeclient.Apply is held
// to client-go's 5 requests a second; the session store's one refused most of 200 simultaneous sign-ins.
func TestEveryInClusterClientHasRaisedLimits(t *testing.T) {
	seen := 0
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if strings.Contains(string(b), "rest.InClusterConfig()") {
			seen++
			if !strings.Contains(string(b), "kubeclient.Apply(") {
				t.Errorf("%s builds a client from the in-cluster configuration without kubeclient.Apply", path)
			}
		}
		return nil
	})
	if err != nil || seen == 0 {
		t.Fatalf("nothing checked: %v", err)
	}
}

// The informers' pods are read with Vinaire's own identity. The one place that may hand them to a person asks the
// cluster about that person first (internal/api/podlist.go); another reader is a new decision of the owner.
func TestPodCacheHasOneReader(t *testing.T) {
	err := filepath.WalkDir("internal", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		src, err := os.ReadFile(path) // #nosec G304,G122 -- the module's own sources
		if err != nil {
			return err
		}
		if strings.Contains(string(src), ".PodCache()") && filepath.ToSlash(path) != "internal/api/podlist.go" {
			t.Errorf("%s reads the pod cache: only internal/api/podlist.go may", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// The informers' names are the search's alone (owner's decision of 2026-12-25).
func TestNameCacheHasOneReader(t *testing.T) {
	err := filepath.WalkDir("internal", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		src, err := os.ReadFile(path) // #nosec G304,G122 -- the module's own sources
		if err != nil {
			return err
		}
		if strings.Contains(string(src), ".NameCache()") && filepath.ToSlash(path) != "internal/api/search.go" {
			t.Errorf("%s reads the name cache: only internal/api/search.go may", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
