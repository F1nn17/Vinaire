import assert from "node:assert/strict";
import test from "node:test";
import { builtinDashboards, dashboardGroups } from "./dashboards/catalog.ts";
import {
  MAX_EXPR,
  dashboardIdRe,
  labelRe,
  metricRe,
  validateDashboard,
  variableNameRe,
} from "./dashboards/model.ts";
import { toGrafana } from "./dashboards/grafana.ts";

// Roadmap Phase 68: the shipped dashboards are code, but they must pass the validator a person's own dashboards pass.

test("there are built-in dashboards and their ids are unique", () => {
  assert.ok(builtinDashboards.length >= 5);
  const ids = builtinDashboards.map((d) => d.id);
  assert.equal(new Set(ids).size, ids.length);
});

test("every built-in dashboard passes the validator", () => {
  for (const d of builtinDashboards) {
    assert.equal(validateDashboard(d), "", d.id);
    assert.match(d.id, dashboardIdRe);
  }
});

test("every group is one the page knows, and every group is used", () => {
  const groups = new Set<string>(dashboardGroups);
  for (const d of builtinDashboards) {
    assert.ok(groups.has(d.group ?? ""), `${d.id}: ${d.group}`);
  }
  for (const g of dashboardGroups) {
    assert.ok(
      builtinDashboards.some((d) => d.group === g),
      `no dashboard in ${g}`,
    );
  }
});

test("a variable a query uses is declared, and every declared one is used", () => {
  for (const d of builtinDashboards) {
    const declared = new Set((d.variables ?? []).map((v) => v.name));
    const used = new Set<string>();
    for (const p of d.panels)
      for (const q of p.queries)
        for (const m of q.expr.matchAll(/\$([a-z][a-z0-9_]*)/g)) used.add(m[1]);
    for (const u of used)
      assert.ok(declared.has(u), `${d.id} uses undeclared $${u}`);
    for (const v of declared)
      assert.ok(used.has(v), `${d.id} declares unused ${v}`);
  }
});

test("variables and the metrics they read are well-formed names", () => {
  for (const d of builtinDashboards) {
    for (const v of d.variables ?? []) {
      assert.match(v.name, variableNameRe, d.id);
      assert.match(v.metric, metricRe, d.id);
      assert.match(v.by, labelRe, d.id);
    }
    if (d.requires) assert.match(d.requires.metric, metricRe, d.id);
  }
});

test("queries are balanced, short and free of template markers", () => {
  for (const d of builtinDashboards) {
    for (const p of d.panels) {
      for (const q of p.queries) {
        const e = q.expr;
        const where = `${d.id}/${p.title}`;
        assert.ok(e.length <= MAX_EXPR, where);
        for (const [o, c] of [
          ["(", ")"],
          ["{", "}"],
          ["[", "]"],
        ]) {
          assert.equal(
            e.split(o).length,
            e.split(c).length,
            `${where}: ${o}${c}`,
          );
        }
        assert.ok(!e.includes("${"), where);
        assert.ok(!e.includes("\n"), where);
      }
    }
  }
});

test("a panel's unit and kind are ones the renderer knows", () => {
  const units = new Set([
    "short",
    "percent",
    "percentunit",
    "bytes",
    "bytesps",
    "seconds",
    "ops",
  ]);
  for (const d of builtinDashboards) {
    for (const p of d.panels) {
      assert.ok(p.kind === "line" || p.kind === "stat", `${d.id}/${p.title}`);
      assert.ok(units.has(p.unit), `${d.id}/${p.title}: ${p.unit}`);
    }
  }
});

test("every built-in dashboard exports to Grafana with the same panel count", () => {
  for (const d of builtinDashboards) {
    const g = toGrafana(d) as { panels?: unknown[]; title?: string };
    assert.equal(g.title, d.title, d.id);
    assert.equal(g.panels?.length, d.panels.length, d.id);
  }
});
