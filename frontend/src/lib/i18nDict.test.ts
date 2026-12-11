import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";

// Roadmap Phase 46: the dictionaries are exact-match text tables. A translation that loses or invents a {placeholder}
// would show "{n}" to a person or drop a value, so the sets must agree.

const read = (f: string): Record<string, string> =>
  JSON.parse(readFileSync(`src/lib/i18n/dict/${f}`, "utf8")) as Record<
    string,
    string
  >;
const ru = read("ru.json");
const en = read("en.json");
const CYR = /[Ѐ-ӿ]/;
const ph = (s: string) =>
  [...new Set(s.match(/\{\w+\}/g) ?? [])].sort().join(",");

test("the dictionaries are non-trivial plain string tables", () => {
  for (const d of [ru, en]) {
    assert.ok(Object.keys(d).length > 100);
    for (const [k, v] of Object.entries(d)) {
      assert.equal(typeof v, "string", k);
      assert.ok(k.trim() !== "" && v.trim() !== "", JSON.stringify(k));
    }
  }
});

test("ru.json is English -> Russian, en.json is Russian -> English", () => {
  for (const k of Object.keys(ru)) {
    assert.ok(!CYR.test(k), `ru key has Cyrillic: ${k.slice(0, 60)}`);
  }
  // sentences must really be translated (names such as "Alertmanager" legitimately stay Latin)
  const sentences = Object.entries(ru).filter(
    ([k]) => k.split(/\s+/).length > 6,
  );
  assert.ok(sentences.length > 50);
  for (const [k, v] of sentences)
    assert.ok(CYR.test(v), `untranslated: ${k.slice(0, 60)}`);
  for (const k of Object.keys(en)) {
    assert.ok(CYR.test(k), `en key without Cyrillic: ${k.slice(0, 60)}`);
  }
});

test("a translation keeps the same {placeholders} as its source", () => {
  for (const [k, v] of Object.entries(ru)) {
    assert.equal(ph(v), ph(k), k.slice(0, 80));
  }
  for (const [k, v] of Object.entries(en)) {
    assert.equal(ph(v), ph(k), k.slice(0, 80));
  }
});

test("no translation carries markup that was not in its source", () => {
  for (const d of [ru, en]) {
    for (const [k, v] of Object.entries(d)) {
      assert.equal(
        /<script|javascript:|onerror\s*=/i.test(v),
        /<script|javascript:|onerror\s*=/i.test(k),
        k.slice(0, 60),
      );
    }
  }
});
