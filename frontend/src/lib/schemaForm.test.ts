import assert from "node:assert/strict";
import test from "node:test";
import {
  applyValue,
  buildSections,
  defaultOf,
  fromInput,
  getAt,
  parseValuesText,
  toInput,
  type Field,
} from "./values/schemaForm.ts";

// Roadmap Phase 43: the schema is a chart author's text and the values are the person's; neither may crash the form.

const f = (over: Partial<Field>): Field => ({
  path: ["a"],
  kind: "string",
  label: "a",
  ...over,
});

function fields(schema: unknown) {
  return buildSections(JSON.stringify(schema)).flatMap((s) => s.fields);
}

test("buildSections refuses text that is not a schema", () => {
  for (const bad of ["", "{", "null", "42", '"x"', "[]", "{}", "undefined"]) {
    assert.deepEqual(buildSections(bad), [], JSON.stringify(bad));
  }
});

test("buildSections maps scalar types, groups by top-level key and puts General first", () => {
  const s = buildSections(
    JSON.stringify({
      type: "object",
      required: ["name"],
      properties: {
        zeta: { type: "object", properties: { on: { type: "boolean" } } },
        name: { type: "string", description: "The name" },
        alpha: {
          type: "object",
          properties: {
            n: { type: "integer", minimum: 1, maximum: 5 },
            x: { type: "number" },
          },
        },
      },
    }),
  );
  assert.deepEqual(
    s.map((x) => x.name),
    ["General", "alpha", "zeta"],
  );
  const name = s[0].fields[0];
  assert.equal(name.kind, "string");
  assert.equal(name.required, true);
  assert.equal(name.description, "The name");
  const n = s[1].fields.find((x) => x.label === "n");
  assert.equal(n?.kind, "integer");
  assert.equal(n?.min, 1);
  assert.equal(n?.max, 5);
  assert.equal(s[1].fields.find((x) => x.label === "x")?.kind, "number");
});

test("a nullable type uses the non-null member; an unknown type is dropped", () => {
  const fs = fields({
    properties: {
      a: { type: ["null", "integer"] },
      b: { type: "null" },
      c: {},
    },
  });
  assert.deepEqual(
    fs.map((x) => [x.label, x.kind]),
    [["a", "integer"]],
  );
});

test("enums, lists and things the form cannot draw", () => {
  const fs = fields({
    properties: {
      mode: { enum: ["a", "b"] },
      huge: { type: "string", enum: Array.from({ length: 101 }, (_, i) => i) },
      tags: { type: "array", items: { type: "string" } },
      ports: { type: "array", items: { type: "integer" } },
      objs: { type: "array", items: { type: "object" } },
      map: { type: "object", additionalProperties: { type: "string" } },
      either: { oneOf: [{ type: "string" }, { type: "integer" }] },
    },
  });
  const by = Object.fromEntries(fs.map((x) => [x.label, x]));
  assert.equal(by.mode.kind, "enum");
  assert.deepEqual(by.mode.enumValues, ["a", "b"]);
  assert.equal(by.huge.kind, "string"); // more than 100 choices is not a dropdown
  assert.equal(by.tags.kind, "list");
  assert.equal(by.tags.itemNumeric, false);
  assert.equal(by.ports.itemNumeric, true);
  assert.equal(by.objs.kind, "yaml");
  assert.equal(by.map.kind, "yaml");
  assert.equal(by.either.kind, "yaml");
});

test("secret-looking names are flagged", () => {
  const fs = fields({
    properties: {
      adminPassword: { type: "string" },
      apiKey: { type: "string" },
      api_key: { type: "string" },
      authToken: { type: "string" },
      replicas: { type: "integer" },
    },
  });
  const by = Object.fromEntries(fs.map((x) => [x.label, x.secretLike]));
  assert.deepEqual(by, {
    adminPassword: true,
    apiKey: true,
    api_key: true,
    authToken: true,
    replicas: false,
  });
});

test("local $ref is followed, a loop and a foreign ref are not", () => {
  const fs = fields({
    $defs: { port: { type: "integer", description: "from def" } },
    properties: {
      p: { $ref: "#/$defs/port" },
      q: { $ref: "#/$defs/port", description: "mine" },
      loop: { $ref: "#/properties/loop" },
      far: { $ref: "https://evil.example/schema.json" },
      missing: { $ref: "#/nope/nothing" },
      esc: { $ref: "#/$defs/a~1b" },
    },
  });
  const by = Object.fromEntries(fs.map((x) => [x.label, x]));
  assert.equal(by.p.kind, "integer");
  assert.equal(by.p.description, "from def");
  assert.equal(by.q.description, "mine");
  assert.equal(by.loop, undefined);
  assert.equal(by.far, undefined);
  assert.equal(by.missing, undefined);
  assert.equal(by.esc, undefined);
});

test("allOf contributes its parts' properties", () => {
  const fs = fields({
    allOf: [
      { properties: { a: { type: "string" } } },
      { properties: { b: { type: "boolean" } } },
    ],
  });
  assert.deepEqual(fs.map((x) => x.label).sort(), ["a", "b"]);
});

test("nesting deeper than the limit becomes one YAML box, not a runaway", () => {
  let schema: Record<string, unknown> = { type: "string" };
  for (let i = 0; i < 12; i++) {
    schema = { type: "object", properties: { k: schema } };
  }
  const fs = fields(schema);
  assert.equal(fs.length, 1);
  assert.equal(fs[0].kind, "yaml");
  assert.ok(fs[0].path.length <= 5);
});

test("the number of fields is capped", () => {
  const properties: Record<string, unknown> = {};
  for (let i = 0; i < 3000; i++) properties[`k${i}`] = { type: "string" };
  assert.equal(fields({ properties }).length, 1500);
});

test("a hostile key is kept as a label and nothing else", () => {
  const fs = fields({
    properties: { __proto__: { type: "string" }, "a/b": { type: "string" } },
  });
  assert.ok(fs.every((x) => typeof x.label === "string"));
  assert.equal(({} as Record<string, unknown>).polluted, undefined);
});

test("parseValuesText: empty is fine, a scalar or a list is not, bad YAML says why", () => {
  assert.equal(parseValuesText("").error, undefined);
  assert.equal(parseValuesText("# only a comment\n").error, undefined);
  assert.equal(parseValuesText("a: 1\n").error, undefined);
  assert.match(parseValuesText("just text").error ?? "", /map/);
  assert.ok(parseValuesText("a: [1, 2").error);
  assert.ok(parseValuesText("a: 1\na: 2\n").error); // duplicate key
});

test("getAt walks maps and stops at anything else", () => {
  const o = { a: { b: [1, 2], c: null } };
  assert.equal(getAt(o, ["a", "b", "1"]), 2);
  assert.equal(getAt(o, ["a", "c", "d"]), undefined);
  assert.equal(getAt(o, ["x", "y"]), undefined);
  assert.equal(getAt(null, ["a"]), undefined);
  assert.equal(getAt("str", ["length"]), undefined);
  assert.equal(getAt(o, []), o);
});

test("defaultOf prefers the chart's own default over the schema's", () => {
  const fld = f({ path: ["a", "b"], schemaDefault: 9 });
  assert.equal(defaultOf({ a: { b: 3 } }, fld), 3);
  assert.equal(defaultOf({}, fld), 9);
  assert.equal(
    defaultOf(
      { a: { b: false } },
      f({ path: ["a", "b"], schemaDefault: true }),
    ),
    false,
  );
});

test("applyValue sets a value and keeps comments and unknown keys", () => {
  const out = applyValue(
    "# keep me\nother: 1\n",
    f({ path: ["image", "tag"] }),
    "v2",
  );
  assert.match(out, /# keep me/);
  assert.match(out, /other: 1/);
  assert.match(out, /image:\n {2}tag: v2/);
});

test("applyValue with undefined removes the key and prunes empty parents", () => {
  const text = "a:\n  b:\n    c: 1\nkeep: 2\n";
  const out = applyValue(text, f({ path: ["a", "b", "c"] }), undefined);
  assert.equal(out.trim(), "keep: 2");
  assert.equal(
    applyValue("a:\n  b: 1\n", f({ path: ["a", "b"] }), undefined),
    "",
  );
});

test("applyValue leaves text with a syntax error exactly as it was", () => {
  const bad = "a: [1, 2";
  assert.equal(applyValue(bad, f({ path: ["a"] }), 5), bad);
});

test("applyValue writes injection-looking strings as one quoted scalar", () => {
  const evil = "x\nevil: true\n${HOME} '\" # c";
  const out = applyValue("", f({ path: ["s"] }), evil);
  const { doc } = parseValuesText(out);
  assert.equal(doc.get("s"), evil);
  assert.equal(doc.has("evil"), false);
});

test("toInput formats by kind", () => {
  assert.equal(toInput(f({}), undefined), "");
  assert.equal(toInput(f({}), null), "");
  assert.equal(toInput(f({ kind: "boolean" }), false), "false");
  assert.equal(toInput(f({ kind: "list" }), ["a", "b"]), "a, b");
  assert.equal(toInput(f({ kind: "list" }), "x"), "x");
  assert.equal(toInput(f({ kind: "yaml" }), { a: [1] }), "a:\n  - 1");
});

test("fromInput: blank removes the override", () => {
  for (const k of ["string", "integer", "list", "yaml"] as const) {
    assert.equal(fromInput(f({ kind: k }), "   \n"), undefined);
  }
});

test("fromInput: integers", () => {
  const i = f({ kind: "integer", min: 1, max: 10 });
  assert.equal(fromInput(i, " 5 "), 5);
  for (const bad of ["1.5", "1e3", "abc", "0x10", "--1", "5 5"]) {
    assert.ok(fromInput(i, bad) instanceof Error, bad);
  }
  assert.match((fromInput(i, "0") as Error).message, /at least 1/);
  assert.match((fromInput(i, "11") as Error).message, /at most 10/);
  assert.equal(fromInput(f({ kind: "integer" }), "-7"), -7);
});

test("fromInput: numbers refuse NaN and Infinity", () => {
  const n = f({ kind: "number", max: 1 });
  assert.equal(fromInput(n, "0.5"), 0.5);
  for (const bad of ["NaN", "Infinity", "-Infinity", "x"]) {
    assert.ok(fromInput(n, bad) instanceof Error, bad);
  }
  assert.ok(fromInput(n, "1.5") instanceof Error);
});

test("fromInput: lists", () => {
  assert.deepEqual(fromInput(f({ kind: "list" }), " a, ,b ,, c"), [
    "a",
    "b",
    "c",
  ]);
  const nums = f({ kind: "list", itemNumeric: true });
  assert.deepEqual(fromInput(nums, "1, 2.5"), [1, 2.5]);
  assert.ok(fromInput(nums, "1, x") instanceof Error);
  assert.ok(fromInput(nums, "1, Infinity") instanceof Error);
});

test("fromInput: yaml parses, and bad yaml gives a one-line error", () => {
  assert.deepEqual(fromInput(f({ kind: "yaml" }), "a: [1, 2]"), { a: [1, 2] });
  const e = fromInput(f({ kind: "yaml" }), "a: [1,\n b: }");
  assert.ok(e instanceof Error);
  assert.ok(!(e as Error).message.includes("\n"));
});

test("fromInput: strings and enums are kept as typed, not trimmed", () => {
  assert.equal(fromInput(f({}), " padded "), " padded ");
  assert.equal(fromInput(f({ kind: "enum" }), "a'b"), "a'b");
});
