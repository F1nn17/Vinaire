import assert from "node:assert/strict";
import test from "node:test";
import {
  dashboardIdRe,
  regexLiteral,
  substitute,
  validateDashboard,
  variableValueRe,
  MAX_PANELS,
  MAX_QUERIES,
  MAX_EXPR,
  type Dashboard,
} from "./dashboards/model.ts";

// Roadmap Phase 68: a person's own dashboard and the variable they choose end up inside a PromQL query, so the
// value of a variable must never be able to break out of its regex string.

const ok = (): Dashboard => ({
  id: "my-board",
  title: "My board",
  group: "Custom",
  panels: [
    { title: "CPU", kind: "line", unit: "percent", queries: [{ expr: "up" }] },
  ],
});

test("substitute puts a validated value into the query, dots escaped", () => {
  assert.equal(
    substitute('up{instance=~"$node"}', ["node"], { node: "10.0.0.1:9100" }),
    'up{instance=~"10\\\\.0\\\\.0\\\\.1:9100"}',
  );
});

test("substitute turns an empty or missing choice into 'all'", () => {
  assert.equal(substitute('x{n=~"$n"}', ["n"], {}), 'x{n=~".*"}');
  assert.equal(substitute('x{n=~"$n"}', ["n"], { n: "" }), 'x{n=~".*"}');
});

test("a value that could break out of the string is replaced by 'all', never spliced in", () => {
  for (const evil of [
    'a"} or vector(1) #',
    "a\\",
    "a b",
    "x\ny",
    "a|b",
    "",
    "a".repeat(201),
  ]) {
    assert.equal(
      substitute('x{n=~"$n"}', ["n"], { n: evil }),
      'x{n=~".*"}',
      JSON.stringify(evil),
    );
  }
});

test("a variable the dashboard does not declare is left alone", () => {
  assert.equal(
    substitute("rate(x[5m]) > $threshold", ["node"], { threshold: "9" }),
    "rate(x[5m]) > $threshold",
  );
});

test("regexLiteral escapes only dots", () => {
  assert.equal(regexLiteral("a.b"), "a\\\\.b");
  assert.equal(regexLiteral("abc"), "abc");
  assert.ok(variableValueRe.test("kube-system"));
  assert.ok(!variableValueRe.test('a"b'));
});

test("dashboard ids are DNS-label-like", () => {
  for (const good of ["a", "a1", "my-board", "a".repeat(42)])
    assert.ok(dashboardIdRe.test(good), good);
  for (const bad of ["", "-a", "a-", "A", "a_b", "a b", "a".repeat(43), "../x"])
    assert.ok(!dashboardIdRe.test(bad), bad);
});

test("validateDashboard accepts a good dashboard", () => {
  assert.equal(validateDashboard(ok()), "");
});

test("validateDashboard refuses what is wrong, with a message", () => {
  const bad: [string, (d: Dashboard) => void][] = [
    ["id", (d) => (d.id = "Bad Id")],
    ["blank title", (d) => (d.title = "   ")],
    ["long title", (d) => (d.title = "x".repeat(81))],
    ["no panels", (d) => (d.panels = [])],
    [
      "too many panels",
      (d) =>
        (d.panels = Array.from(
          { length: MAX_PANELS + 1 },
          () => ok().panels[0],
        )),
    ],
    ["panel title", (d) => (d.panels[0].title = "")],
    ["no queries", (d) => (d.panels[0].queries = [])],
    [
      "too many queries",
      (d) =>
        (d.panels[0].queries = Array.from({ length: MAX_QUERIES + 1 }, () => ({
          expr: "up",
        }))),
    ],
    ["blank expr", (d) => (d.panels[0].queries = [{ expr: " " }])],
    [
      "long expr",
      (d) => (d.panels[0].queries = [{ expr: "x".repeat(MAX_EXPR + 1) }]),
    ],
    [
      "variable name",
      (d) =>
        (d.variables = [
          { name: "Node", label: "n", metric: "up", by: "instance" },
        ]),
    ],
    [
      "variable metric",
      (d) =>
        (d.variables = [
          { name: "node", label: "n", metric: "up{", by: "instance" },
        ]),
    ],
    [
      "variable label",
      (d) =>
        (d.variables = [{ name: "node", label: "n", metric: "up", by: "a-b" }]),
    ],
  ];
  for (const [what, mutate] of bad) {
    const d = ok();
    mutate(d);
    assert.notEqual(validateDashboard(d), "", what);
  }
});
