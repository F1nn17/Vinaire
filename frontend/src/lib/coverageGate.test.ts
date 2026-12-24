// The coverage gate itself (scripts/coverage.mjs, Roadmap Phase 137): it must fail a drop of more than half a point.
import assert from "node:assert/strict";
import { test } from "node:test";

import { goPercent, lcovPercent, withinTolerance } from "../../scripts/coverage.mjs";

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
