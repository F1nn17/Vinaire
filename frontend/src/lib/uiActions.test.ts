import assert from "node:assert/strict";
import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { test } from "node:test";
import { fileURLToPath } from "node:url";

// docs/ui-actions.md is the list of what the interface can do to a cluster or to Vinaire.
const src = fileURLToPath(new URL("..", import.meta.url));
const doc = readFileSync(join(src, "../../docs/ui-actions.md"), "utf8");

// exported functions of lib/api that send a POST, PUT, PATCH or DELETE
function writers(): string[] {
  const dir = join(src, "lib/api");
  return readdirSync(dir)
    .filter((f) => f.endsWith(".ts") && !f.endsWith(".test.ts"))
    .flatMap((f) =>
      readFileSync(join(dir, f), "utf8").split(
        /^(?=(?:export )?(?:async )?function |export const )/m,
      ),
    )
    .flatMap((part) => {
      const name = part.match(
        /^export (?:async )?(?:function|const) (\w+)/,
      )?.[1];
      const writes =
        /method:\s*"(POST|PUT|PATCH|DELETE)"/.test(part) ||
        /\bdel\(/.test(part);
      return name && writes ? [name] : [];
    });
}

test("every writing call of lib/api is in docs/ui-actions.md", () => {
  const found = writers();
  assert.ok(found.length > 40, `only ${found.length} writing calls found`);
  const missing = found.filter((name) => !doc.includes(`| \`${name}\` |`));
  assert.deepEqual(missing, []);
});

test("a test named in docs/ui-actions.md mentions the call", () => {
  const rows = [...doc.matchAll(/^\| `(\w+)` \|.*\| ([^|]*) \|\r?$/gm)];
  assert.ok(rows.length > 40);
  for (const [, name, tests] of rows) {
    const files = [...tests.matchAll(/`tests\/([\w.]+\.test\.tsx)`/g)].map(
      (m) => m[1],
    );
    if (files.length === 0) continue;
    for (const file of files) {
      const text = readFileSync(join(src, "tests", file), "utf8");
      assert.match(text, new RegExp(`\\b${name}\\b`), `${file}: ${name}`);
    }
  }
});
