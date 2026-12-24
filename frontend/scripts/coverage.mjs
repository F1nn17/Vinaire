// The coverage gate (Roadmap Phase 137). The numbers of main are kept in .github/coverage-baseline.json; CI fails when a
// number gets worse by more than TOLERANCE percentage points.
//
//   node frontend/scripts/coverage.mjs go <cover.out>        statements of the Go module
//   node frontend/scripts/coverage.mjs frontend <lcov.info>  lines of the pure logic in frontend/src/lib
//   add --update to write the measured number as the new baseline
//
// The frontend number counts EVERY file of src/lib, also one no test loads (Node's report leaves those out, which would
// make deleting a test look like an improvement). Components and pages are covered by the browser tests, not by this.
import { readFileSync, readdirSync, writeFileSync } from "node:fs";
import { dirname, join, relative, resolve } from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";

export const TOLERANCE = 0.5;

const here = dirname(fileURLToPath(import.meta.url));
const frontendRoot = resolve(here, "..");
const baselineFile = resolve(frontendRoot, "..", ".github", "coverage-baseline.json");
// Generated from keycloak/theme (check:keycloak-theme), not logic.
const generated = new Set(["src/lib/keycloakThemeFiles.ts"]);

const percent = (covered, total) => Math.round((10000 * covered) / total) / 100;

/** Statement coverage of a Go cover profile ("file:l.c,l.c statements count"). */
export function goPercent(profile) {
  const blocks = new Map();
  for (const line of profile.split("\n")) {
    const m = /^(\S+:\d+\.\d+,\d+\.\d+) (\d+) (\d+)\r?$/.exec(line);
    if (!m) continue;
    const hit = Number(m[3]) > 0 || (blocks.get(m[1])?.hit ?? false);
    blocks.set(m[1], { statements: Number(m[2]), hit });
  }
  let covered = 0;
  let total = 0;
  for (const b of blocks.values()) {
    total += b.statements;
    if (b.hit) covered += b.statements;
  }
  if (total === 0) throw new Error("the Go cover profile has no statements");
  return percent(covered, total);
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

export function libFiles(root = frontendRoot) {
  const files = new Map();
  const walk = (dir) => {
    for (const e of readdirSync(dir, { withFileTypes: true })) {
      const path = join(dir, e.name);
      if (e.isDirectory()) walk(path);
      else if (/\.ts$/.test(e.name) && !/\.(test|d)\.ts$/.test(e.name)) {
        const rel = relative(root, path).replaceAll("\\", "/");
        if (!generated.has(rel)) files.set(rel, readFileSync(path, "utf8").split("\n").length);
      }
    }
  };
  walk(join(root, "src", "lib"));
  return files;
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
  if (!["go", "frontend"].includes(kind) || !report) {
    console.error("usage: coverage.mjs go|frontend <report> [--update]");
    return 2;
  }
  const text = readFileSync(report, "utf8");
  const measured = kind === "go" ? goPercent(text) : lcovPercent(text, libFiles());
  const baseline = readBaseline();
  if (update) {
    baseline[kind] = measured;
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
  if (!withinTolerance(measured, want)) {
    console.error(
      `::error::${kind} coverage fell from ${want}% to ${measured}%. Add tests; lowering the baseline is a decision that is argued for in the pull request.`,
    );
    return 1;
  }
  if (measured - want > TOLERANCE) {
    console.log(`::notice::${kind} coverage rose to ${measured}% - raise the baseline with --update`);
  }
  return 0;
}

if (process.argv[1] && import.meta.url === pathToFileURL(resolve(process.argv[1])).href) {
  process.exit(main(process.argv.slice(2)));
}
