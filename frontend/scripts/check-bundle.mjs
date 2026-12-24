// The size budget of the static export (Roadmap Phase 138): run after `npm run build`. Sizes are gzip,
// which is near what a browser downloads. A budget is raised here, on purpose and in a review, not by
// accident: when a change goes over it, look first at what got heavier.
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import zlib from "node:zlib";

// KiB, about 10% above what was measured when the budget was set.
const BUDGET = {
  // the scripts and styles one page's HTML asks for before anything runs — the heaviest page
  firstLoadJS: 610,
  firstLoadCSS: 10,
  // every script and style of the export, the editor's and the charts' lazy chunks included
  allJS: 4400,
  allCSS: 41,
};

const out = path.join(path.dirname(fileURLToPath(import.meta.url)), "../out");
if (!fs.existsSync(out)) {
  console.error("no out/ directory: run `npm run build` first");
  process.exit(1);
}

const files = fs
  .readdirSync(out, { recursive: true })
  .map((f) => String(f).replaceAll("\\", "/"));
const cache = new Map();
const gz = (f) => {
  if (!cache.has(f))
    cache.set(f, zlib.gzipSync(fs.readFileSync(path.join(out, f))).length);
  return cache.get(f);
};
const sum = (list) => list.reduce((n, f) => n + gz(f), 0) / 1024;

const size = { firstLoadJS: 0, firstLoadCSS: 0, allJS: 0, allCSS: 0 };
let heaviest = "";
for (const page of files.filter((f) => f.endsWith(".html"))) {
  const html = fs.readFileSync(path.join(out, page), "utf8");
  const asked = new Set(
    [...html.matchAll(/(?:src|href)="\/(_next\/static\/[^"?]+)/g)].map((m) =>
      decodeURIComponent(m[1]),
    ),
  );
  const js = sum([...asked].filter((f) => f.endsWith(".js")));
  if (js > size.firstLoadJS) [size.firstLoadJS, heaviest] = [js, page];
  size.firstLoadCSS = Math.max(
    size.firstLoadCSS,
    sum([...asked].filter((f) => f.endsWith(".css"))),
  );
}
size.allJS = sum(files.filter((f) => f.endsWith(".js")));
size.allCSS = sum(files.filter((f) => f.endsWith(".css")));

let failed = !size.firstLoadJS; // nothing found would mean the check looks in the wrong place
for (const [name, limit] of Object.entries(BUDGET)) {
  const over = size[name] > limit;
  failed ||= over;
  console.log(
    `${over ? "OVER " : "ok   "}${name.padEnd(13)} ${size[name].toFixed(1).padStart(8)} KiB  (budget ${limit})`,
  );
}
console.log(`heaviest page: ${heaviest}`);
if (failed) process.exit(1);
