// The coverage gate itself (scripts/coverage.mjs, Roadmap Phase 137): it must fail a drop of more than half a point.
import assert from "node:assert/strict";
import { test } from "node:test";

import {
  goPackagePercents,
  goPercent,
  lcovPercent,
  packageReport,
  screensPercent,
  withinTolerance,
} from "../../scripts/coverage.mjs";

test("a drop of more than 0.5 points fails, a smaller one and a rise pass", () => {
  assert.equal(withinTolerance(49.5, 50), true);
  assert.equal(withinTolerance(49.49, 50), false);
  assert.equal(withinTolerance(60, 50), true);
});

test("Go statements are counted once per block", () => {
  const profile = [
    "mode: set",
    "a.go:1.1,2.2 3 1",
    "a.go:3.1,4.2 1 0",
    "a.go:3.1,4.2 1 1",
    "b.go:1.1,2.2 4 0",
  ].join("\n");
  assert.equal(goPercent(profile), 50);
  assert.throws(() => goPercent("mode: set\n"));
});

test("a file no test loads counts as not covered", () => {
  const lcov = "SF:src/lib/a.ts\nLH:10\nLF:10\nend_of_record\n";
  const files = new Map([
    ["src/lib/a.ts", 10],
    ["src/lib/b.ts", 30],
  ]);
  assert.equal(lcovPercent(lcov, files), 25);
});

test("each gated Go package has a floor of its own", () => {
  const m = "github.com/f1nn17/vinaire/backend";
  const profile = [
    "mode: set",
    `${m}/internal/authn/a.go:1.1,2.2 3 1`,
    `${m}/internal/authn/a.go:3.1,4.2 1 0`,
    `${m}/internal/api/b.go:1.1,2.2 4 1`,
    `${m}/main.go:1.1,2.2 1 0`,
  ].join("\n");
  const measured = goPackagePercents(profile);
  assert.deepEqual([...measured], [
    [".", 0],
    ["internal/api", 100],
    ["internal/authn", 75],
  ]);
  const gated = ["internal/api", "internal/authn"];
  assert.deepEqual(packageReport(measured, { "internal/api": 100.5, "internal/authn": 70 }, gated).failures, []);
  // a gain elsewhere doesn't pay for a loss here; a missing package or minimum is a failure too
  assert.equal(packageReport(measured, { "internal/api": 50, "internal/authn": 76 }, gated).failures.length, 1);
  assert.equal(packageReport(measured, { "internal/api": 50 }, gated).failures.length, 1);
  assert.equal(packageReport(measured, { "internal/gitops": 50 }, ["internal/gitops"]).failures.length, 1);
});

test("a screen the report leaves out is an error, not a better number", () => {
  const lcov = "SF:src/app/a.tsx\nLF:10\nLH:5\nend_of_record\n";
  assert.equal(screensPercent(lcov, new Map([["src/app/a.tsx", 12]])), 50);
  assert.throws(() =>
    screensPercent(
      lcov,
      new Map([
        ["src/app/a.tsx", 12],
        ["src/components/b.tsx", 3],
      ]),
    ),
  );
});
