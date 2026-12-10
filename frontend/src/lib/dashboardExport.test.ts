import assert from "node:assert/strict";
import test from "node:test";
import { formatPanelValue } from "./dashboards/format.ts";
import { toGrafana } from "./dashboards/grafana.ts";
import type { Dashboard } from "./dashboards/model.ts";

test("formatPanelValue: units and the edge cases", () => {
  assert.equal(formatPanelValue(NaN, "short"), "—");
  assert.equal(formatPanelValue(Infinity, "bytes"), "—");
  assert.equal(formatPanelValue(5, "percent"), "5.0 %");
  assert.equal(formatPanelValue(42, "percent"), "42 %");
  assert.equal(formatPanelValue(0.5, "percentunit"), "50 %");
  assert.equal(formatPanelValue(0.05, "percentunit"), "5.0 %");
  assert.equal(formatPanelValue(0, "bytes"), "0 B");
  assert.equal(formatPanelValue(1536, "bytes"), "1.5 KiB");
  assert.equal(formatPanelValue(-2048, "bytes"), "-2.0 KiB");
  assert.equal(formatPanelValue(1024 ** 2 * 200, "bytes"), "200 MiB");
  assert.equal(formatPanelValue(1024, "bytesps"), "1.0 KiB/s");
  assert.equal(formatPanelValue(2, "seconds"), "2.00 s");
  assert.equal(formatPanelValue(0.25, "seconds"), "250 ms");
  assert.equal(formatPanelValue(12, "ops"), "12/s");
  assert.equal(formatPanelValue(2_500_000, "short"), "2.5M");
  assert.equal(formatPanelValue(0.5, "short"), "0.500");
  assert.equal(formatPanelValue(0.001, "short"), "1.0e-3");
  assert.equal(formatPanelValue(0, "short"), "0");
});

const board: Dashboard = {
  id: "b".repeat(60),
  title: "Board",
  group: "Custom",
  variables: [{ name: "node", label: "Node", metric: "up", by: "instance" }],
  panels: [
    {
      title: "A",
      kind: "stat",
      unit: "bytesps",
      queries: [{ expr: "x", legend: "{pod} total" }],
    },
    {
      title: "B",
      kind: "line",
      unit: "ops",
      queries: [{ expr: "y" }, { expr: "z" }],
    },
  ],
};

test("toGrafana: uid is bounded, units and legends are translated", () => {
  // eslint-disable-next-line @typescript-eslint/no-explicit-any
  const g = toGrafana(board) as Record<string, any>;
  assert.ok(g.uid.length <= 40 && g.uid.startsWith("vinaire-"));
  assert.equal(g.templating.list[0].query.query, "label_values(up, instance)");
  assert.equal(g.panels[0].type, "stat");
  assert.equal(g.panels[0].fieldConfig.defaults.unit, "Bps");
  assert.equal(g.panels[0].targets[0].legendFormat, "{{pod}} total");
  assert.equal(g.panels[1].type, "timeseries");
  assert.deepEqual(
    g.panels[1].targets.map((t: { refId: string }) => t.refId),
    ["A", "B"],
  );
  assert.equal(g.panels[1].targets[0].legendFormat, "");
});

test("toGrafana: the typed text stays data (the result is plain JSON)", () => {
  const d = structuredClone(board);
  d.title = '"}; alert(1);//';
  const g = toGrafana(d);
  assert.equal(JSON.parse(JSON.stringify(g)).title, d.title);
});
