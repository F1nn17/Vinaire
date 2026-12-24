# CI status

Written by a weekly workflow ([ci-status.yml](../.github/workflows/ci-status.yml)); don't edit by hand. A snapshot, not a
live view: the Actions tab is the source.

- Date: 2026-12-24
- Head of main: `2fa2a3748e8fdbd56e181572cad7d37cd3cbbc84`
- Coverage baseline (CI fails on a drop of more than 0.5 points): Go 55.82% of statements, frontend logic 20.24% of lines, screens 6.37% of lines

## Newest run of each workflow on main

| Workflow | Result | Date | Commit | Run |
|---|---|---|---|---|
| ci.yml | success | 2026-12-24 | `2fa2a37` | [run](https://github.com/F1nn17/Vinaire/actions/runs/51576183540) |
| security.yml | success | 2026-12-24 | `2fa2a37` | [run](https://github.com/F1nn17/Vinaire/actions/runs/51564435336) |
| codeql.yml | success | 2026-12-24 | `2fa2a37` | [run](https://github.com/F1nn17/Vinaire/actions/runs/51564435337) |
| scorecard.yml | success | 2026-12-24 | `2fa2a37` | [run](https://github.com/F1nn17/Vinaire/actions/runs/51564435298) |
| mutation.yml | no run | | | |
| image-policy.yml | no run | | | |
| release.yml | success | 2026-12-17 | `1ec0361` | [run](https://github.com/F1nn17/Vinaire/actions/runs/50074394949) |

## Open code scanning alerts

Decisions are kept by alert number in [alert-triage.tsv](../.github/alert-triage.tsv). Nothing is dismissed by this
file: dismissing an alert on GitHub is the owner's action.

| Tool | Rule | Decision | Reason | Alerts |
|---|---|---|---|---|
| CodeQL | go/log-injection | false positive | the only logger is slog's text handler, which quotes a value with a line break, so a request cannot write a line of its own (TestAValueFromARequestCannotForgeALogLine, TestTheLogIsWrittenOnlyThroughSlog) | #56 #55 #54 #53 #52 #51 #50 #49 #48 #47 #46 #45 #44 #43 #42 #41 #40 #39 #38 #37 #36 #35 #34 #33 #32 #31 #30 #29 #28 #27 #26 #25 #24 #23 #22 #21 #20 #19 #18 #17 |
| CodeQL | go/clear-text-logging | false positive | the logged error is about CATALOG_RECIPES, the operator's file; a recipe has no password value, only the names of Secrets and keys | #16 |
| CodeQL | go/request-forgery | won't fix | by design: the Keycloak address is typed by a person with the auth.vinaire.io right and is reached only through internal/netguard (https, no loopback or link-local) | #15 #14 |
| CodeQL | go/bad-redirect-check | false positive | a root-relative Location is given the proxy's prefix, so it stays on Vinaire's origin (TestAPodsRootRelativeRedirectStaysUnderTheProxy) | #13 |
| CodeQL | go/path-injection | false positive | the path is checked by contained() before it is opened (TestStaticHandlerCannotEscapeItsDirectory) | #12 #11 |
| CodeQL | go/disabled-certificate-check | won't fix | reviewed: the hop to a pod inside the API server's tunnel, and an identity probe of a local cluster that sends nothing (TestInsecureSkipVerifyOnlyWhereReviewed) | #10 #9 |
| Scorecard | CIIBestPracticesID | owner | OpenSSF Best Practices badge: needs the owner to register the project | #8 |
| Scorecard | MaintainedID | owner | the repository is younger than 90 days; closes by itself | #7 |
| Scorecard | CodeReviewID | owner | one maintainer: there is nobody to approve a pull request | #6 |
| Scorecard | SASTID | no action | counts analysed commits since CodeQL was added; rises as pull requests are merged | #5 |
| Scorecard | VulnerabilitiesID | fixed in Phase 143 | dependency updates in the two lockfiles; see CHANGELOG | #4 |
| Scorecard | SecurityPolicyID | fixed in Phase 143 | SECURITY.md links the private reporting page; private vulnerability reporting still has to be switched on by the owner | #3 |
| Scorecard | BranchProtectionID | owner | branch protection is a repository setting | #2 |
