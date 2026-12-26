// The coverage gate (Roadmap Phase 137). The numbers of main are kept in .github/coverage-baseline.json; CI fails when a
// number gets worse by more than TOLERANCE percentage points.
//
//   node frontend/scripts/coverage.mjs go <cover.out>        statements of the Go module, and of each package
//   node frontend/scripts/coverage.mjs frontend <lcov.info>  lines of the pure logic in frontend/src/lib
//   node frontend/scripts/coverage.mjs screens <lcov.info>   lines of the screens (src/app and src/components, *.tsx)
//                                                            that the component tests run
//   add --update to write the measured number as the new baseline
//
// The frontend number counts EVERY file of src/lib, also one no test loads (Node's report leaves those out, which would
// make deleting a test look like an improvement). The screens are measured apart, so that neither figure hides the other.
//
// The security packages (gatedPackages) also have a floor of their own, so that a loss in one of them can't be paid for
// by new tests somewhere else.
import { readFileSync, readdirSync, writeFileSync } from "node:fs";
import { dirname, join, relative, resolve } from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";

export const TOLERANCE = 0.5;

/** Go packages with their own minimum in the baseline ("goPackages"), relative to the module. */
export const gatedPackages = ["internal/api", "internal/api/backups", "internal/api/catalog", "internal/api/clusteradmin", "internal/api/machine", "internal/api/nodes", "internal/api/signin", "internal/authn", "internal/clusters", "internal/gitops", "internal/oidcbroker", "internal/stream"];

const moduleName = "github.com/f1nn17/vinaire/backend";

const here = dirname(fileURLToPath(import.meta.url));
const frontendRoot = resolve(here, "..");
const baselineFile = resolve(frontendRoot, "..", ".github", "coverage-baseline.json");
// Generated from keycloak/theme (check:keycloak-theme), not logic.
const generated = new Set(["src/lib/keycloakThemeFiles.ts"]);

const percent = (covered, total) => Math.round((10000 * covered) / total) / 100;

function goBlocks(profile) {
  const blocks = new Map();
  for (const line of profile.split("\n")) {
    const m = /^(\S+:\d+\.\d+,\d+\.\d+) (\d+) (\d+)\r?$/.exec(line);
    if (!m) continue;
    const hit = Number(m[3]) > 0 || (blocks.get(m[1])?.hit ?? false);
    blocks.set(m[1], { statements: Number(m[2]), hit });
  }
  return blocks;
}

/** Statement coverage of a Go cover profile ("file:l.c,l.c statements count"). */
export function goPercent(profile) {
  let covered = 0;
  let total = 0;
  for (const b of goBlocks(profile).values()) {
    total += b.statements;
    if (b.hit) covered += b.statements;
  }
  if (total === 0) throw new Error("the Go cover profile has no statements");
  return percent(covered, total);
}

/** The same per package: a sorted Map of package directory (relative to the module, "." for its root) to percent. */
export function goPackagePercents(profile) {
  const sums = new Map();
  for (const [key, b] of goBlocks(profile)) {
    const file = key.slice(0, key.lastIndexOf(":"));
    const dir = file.slice(0, file.lastIndexOf("/"));
    const name = dir === moduleName ? "." : dir.replace(`${moduleName}/`, "");
    const sum = sums.get(name) ?? { covered: 0, total: 0 };
    sum.total += b.statements;
    if (b.hit) sum.covered += b.statements;
    sums.set(name, sum);
  }
  return new Map(
    [...sums]
      .filter(([, s]) => s.total > 0)
      .sort(([a], [b]) => a.localeCompare(b))
      .map(([name, s]) => [name, percent(s.covered, s.total)]),
  );
}

/** The table CI prints, and the gated packages that are below their minimum or not measured at all. */
export function packageReport(measured, minimums, gated = gatedPackages, tolerance = TOLERANCE) {
  const rows = ["| Package | Statements | Minimum | |", "|---|---|---|---|"];
  const failures = [];
  for (const [name, value] of measured) {
    const min = minimums[name];
    const ok = min === undefined || withinTolerance(value, min, tolerance);
    rows.push(`| ${name} | ${value.toFixed(2)}% | ${min === undefined ? "" : `${min.toFixed(2)}%`} | ${ok ? "" : "below"} |`);
  }
  for (const name of gated) {
    const min = minimums[name];
    const value = measured.get(name);
    if (typeof min !== "number") failures.push(`${name}: no minimum in .github/coverage-baseline.json`);
    else if (value === undefined) failures.push(`${name}: not in the cover profile`);
    else if (!withinTolerance(value, min, tolerance)) failures.push(`${name}: coverage fell from ${min}% to ${value}%`);
  }
  return { table: rows.join("\n"), failures };
}

/** Line coverage over `files` (path -> number of lines); a file the report does not name counts as not covered. */
export function lcovPercent(lcov, files) {
  const seen = new Map();
  let current = "";
  for (const raw of lcov.split("\n")) {
    const line = raw.trim();
    if (line.startsWith("SF:")) {
      current = line.slice(3).replaceAll("\\", "/");
      seen.set(current, { found: 0, hit: 0 });
    } else if (line.startsWith("LF:") && seen.has(current)) seen.get(current).found = Number(line.slice(3));
    else if (line.startsWith("LH:") && seen.has(current)) seen.get(current).hit = Number(line.slice(3));
  }
  let covered = 0;
  let total = 0;
  for (const [file, lines] of files) {
    const name = [...seen.keys()].find((sf) => sf === file || sf.endsWith(`/${file}`));
    const r = name === undefined ? { found: lines, hit: 0 } : seen.get(name);
    total += r.found;
    covered += r.hit;
  }
  if (total === 0) throw new Error("no lines to measure");
  return percent(covered, total);
}

/** True when `measured` is not worse than `baseline` by more than the tolerance. */
export function withinTolerance(measured, baseline, tolerance = TOLERANCE) {
  return baseline - measured <= tolerance + 1e-9;
}

function sourceFiles(root, dirs, wanted) {
  const files = new Map();
  const walk = (dir) => {
    for (const e of readdirSync(dir, { withFileTypes: true })) {
      const path = join(dir, e.name);
      if (e.isDirectory()) walk(path);
      else if (wanted.test(e.name) && !/\.(test|d)\.tsx?$/.test(e.name)) {
        const rel = relative(root, path).replaceAll("\\", "/");
        if (!generated.has(rel)) files.set(rel, readFileSync(path, "utf8").split("\n").length);
      }
    }
  };
  for (const d of dirs) walk(join(root, "src", d));
  return files;
}

export function libFiles(root = frontendRoot) {
  return sourceFiles(root, ["lib"], /\.ts$/);
}

export function screenFiles(root = frontendRoot) {
  return sourceFiles(root, ["app", "components"], /\.tsx$/);
}

/**
 * Line coverage of the screens. Every screen must be named in the report (vitest.config.ts includes them all): a count
 * of source lines can't stand in for the executable lines of a file the report left out, so that is an error.
 */
export function screensPercent(lcov, files) {
  const named = lcov
    .split("\n")
    .filter((l) => l.startsWith("SF:"))
    .map((l) => l.slice(3).trim().replaceAll("\\", "/"));
  const missing = [...files.keys()].filter((f) => !named.some((n) => n === f || n.endsWith(`/${f}`)));
  if (missing.length > 0) {
    throw new Error(`the screen coverage report leaves out ${missing.length} files, for example ${missing[0]}`);
  }
  return lcovPercent(lcov, files);
}

// Read first and handle "not there", rather than asking first: the file could change between the two.
function readBaseline() {
  try {
    return JSON.parse(readFileSync(baselineFile, "utf8"));
  } catch (err) {
    if (err.code === "ENOENT") return {};
    throw err;
  }
}

function main(args) {
  const update = args.includes("--update");
  const [kind, report] = args.filter((a) => a !== "--update");
  if (!["go", "frontend", "screens"].includes(kind) || !report) {
    console.error("usage: coverage.mjs go|frontend|screens <report> [--update]");
    return 2;
  }
  const text = readFileSync(report, "utf8");
  const measured =
    kind === "go" ? goPercent(text) : kind === "screens" ? screensPercent(text, screenFiles()) : lcovPercent(text, libFiles());
  const packages = kind === "go" ? goPackagePercents(text) : null;
  const baseline = readBaseline();
  if (update) {
    baseline[kind] = measured;
    if (packages) {
      baseline.goPackages = Object.fromEntries(gatedPackages.map((name) => [name, packages.get(name)]));
    }
    writeFileSync(baselineFile, `${JSON.stringify(baseline, null, 2)}\n`);
    console.log(`${kind}: baseline set to ${measured}%`);
    return 0;
  }
  const want = baseline[kind];
  if (typeof want !== "number") {
    console.error(`::error::${kind}: no baseline in .github/coverage-baseline.json (measured ${measured}%)`);
    return 1;
  }
  console.log(`${kind} coverage: ${measured}% (baseline ${want}%, allowed to drop by ${TOLERANCE} points)`);
  let failed = false;
  if (packages) {
    const { table, failures } = packageReport(packages, baseline.goPackages ?? {});
    console.log(`\n${table}\n`);
    for (const f of failures) console.error(`::error::${f}. Add tests; lowering a minimum is argued for in the pull request.`);
    failed = failures.length > 0;
  }
  if (!withinTolerance(measured, want)) {
    console.error(
      `::error::${kind} coverage fell from ${want}% to ${measured}%. Add tests; lowering the baseline is a decision that is argued for in the pull request.`,
    );
    return 1;
  }
  if (measured - want > TOLERANCE) {
    console.log(`::notice::${kind} coverage rose to ${measured}% - raise the baseline with --update`);
  }
  return failed ? 1 : 0;
}

if (process.argv[1] && import.meta.url === pathToFileURL(resolve(process.argv[1])).href) {
  process.exit(main(process.argv.slice(2)));
}
