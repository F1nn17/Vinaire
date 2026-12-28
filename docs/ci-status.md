# CI status

Written by a weekly workflow ([ci-status.yml](../.github/workflows/ci-status.yml)); don't edit by hand. A snapshot, not a
live view: the Actions tab is the source.

- Date: 2026-12-28
- Head of main: `e130c5fc9752d30a0b55618f8fb77bbdc56f8bdf`
- Coverage baseline (CI fails on a drop of more than 0.5 points): Go 62.38% of statements, frontend logic 20.24% of lines, screens 46.65% of lines

## Newest run of each workflow on main

| Workflow | Result | Date | Commit | Run |
|---|---|---|---|---|
| ci.yml | success | 2026-12-27 | `e130c5f` | [run](https://github.com/F1nn17/Vinaire/actions/runs/52117114928) |
| security.yml | success | 2026-12-28 | `e130c5f` | [run](https://github.com/F1nn17/Vinaire/actions/runs/52315754055) |
| codeql.yml | success | 2026-12-27 | `e130c5f` | [run](https://github.com/F1nn17/Vinaire/actions/runs/52116012889) |
| scorecard.yml | success | 2026-12-27 | `e130c5f` | [run](https://github.com/F1nn17/Vinaire/actions/runs/52116012770) |
| mutation.yml | failure | 2026-12-27 | `159411d` | [run](https://github.com/F1nn17/Vinaire/actions/runs/52083451159) |
| image-policy.yml | no run | | | |
| release.yml | success | 2026-12-27 | `e130c5f` | [run](https://github.com/F1nn17/Vinaire/actions/runs/52119920282) |

## Open code scanning alerts

Decisions are kept by alert number in [alert-triage.tsv](../.github/alert-triage.tsv). Nothing is dismissed by this
file: dismissing an alert on GitHub is the owner's action.

| Tool | Rule | Decision | Reason | Alerts |
|---|---|---|---|---|
| CodeQL | go/log-injection | not triaged |  | #61 #60 |
| Scorecard | PinnedDependenciesID | not triaged |  | #58 #57 |
| CodeQL | go/log-injection | false positive | the only logger is slog's text handler, which quotes a value with a line break, so a request cannot write a line of its own (TestAValueFromARequestCannotForgeALogLine, TestTheLogIsWrittenOnlyThroughSlog) | #56 #55 #54 #53 #52 #51 #50 #49 #48 #47 #45 #44 #43 #42 #41 #40 #39 #38 #37 #36 #35 #34 #33 #30 #29 #28 #27 #26 #25 #24 #23 #22 #21 #20 #19 #18 #17 |
| CodeQL | go/clear-text-logging | false positive | the logged error is about CATALOG_RECIPES, the operator's file; a recipe has no password value, only the names of Secrets and keys | #16 |
| CodeQL | go/request-forgery | won't fix | by design: the Keycloak address is typed by a person with the auth.vinaire.io right and is reached only through internal/netguard (https, no loopback or link-local) | #15 #14 |
| CodeQL | go/bad-redirect-check | false positive | a root-relative Location is given the proxy's prefix, so it stays on Vinaire's origin (TestAPodsRootRelativeRedirectStaysUnderTheProxy) | #13 |
| CodeQL | go/path-injection | false positive | the path is checked by contained() before it is opened (TestStaticHandlerCannotEscapeItsDirectory) | #12 #11 |
| CodeQL | go/disabled-certificate-check | won't fix | reviewed: the hop to a pod inside the API server's tunnel, and an identity probe of a local cluster that sends nothing (TestInsecureSkipVerifyOnlyWhereReviewed) | #10 #9 |
| Scorecard | CIIBestPracticesID | owner | OpenSSF Best Practices badge: needs the owner to register the project | #8 |
| Scorecard | CodeReviewID | owner | one maintainer: there is nobody to approve a pull request | #6 |
| Scorecard | VulnerabilitiesID | fixed in Phase 143 | dependency updates in the two lockfiles; see CHANGELOG | #4 |
| Scorecard | BranchProtectionID | owner | branch protection is a repository setting | #2 |
