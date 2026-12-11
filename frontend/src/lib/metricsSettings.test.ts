import assert from "node:assert/strict";
import test from "node:test";
import { parse } from "yaml";
import {
  applySettings,
  readSettings,
  toMiB,
  validSelector,
  volumeChangeError,
  type StackSettings,
} from "./metricsSettings.ts";

// Roadmap Phase 37: the metrics stack's settings are edited into the release's own values.

const base: StackSettings = {
  retentionDays: 14,
  nodeSelector: "",
  alertmanager: false,
  volumeSize: "",
};

test("toMiB accepts only the shapes the backend accepts", () => {
  assert.equal(toMiB("512Mi"), 512);
  assert.equal(toMiB("10Gi"), 10240);
  assert.equal(toMiB("1Ti"), 1048576);
  for (const bad of [
    "",
    "0Gi",
    "01Gi",
    "10gi",
    "10G",
    "10",
    "-1Gi",
    "1.5Gi",
    " 1Gi",
    "1Gi ",
    "1Gi\n",
    "100000Gi",
    "1Ki",
    "Gi",
  ]) {
    assert.equal(toMiB(bad), null, JSON.stringify(bad));
  }
});

test("volumeChangeError: a claim may stay or grow, never shrink", () => {
  assert.equal(volumeChangeError("10Gi", ""), null);
  assert.equal(volumeChangeError("10Gi", "10Gi"), null);
  assert.equal(volumeChangeError("10Gi", "20Gi"), null);
  assert.equal(volumeChangeError("10Gi", "10240Mi"), null);
  assert.match(volumeChangeError("10Gi", "5Gi") ?? "", /only grow/);
  assert.match(volumeChangeError("1Ti", "1000Gi") ?? "", /only grow/);
  assert.match(volumeChangeError("10Gi", "lots") ?? "", /look like/);
  // an unknown current size cannot be compared, so any well-formed size passes
  assert.equal(volumeChangeError("", "5Gi"), null);
  assert.equal(volumeChangeError("weird", "5Gi"), null);
});

test("validSelector", () => {
  for (const ok of [
    "",
    "disk=ssd",
    "kubernetes.io/os=linux",
    "a=",
    "example.com/k_1=v-2.x",
  ]) {
    assert.equal(validSelector(ok), true, ok);
  }
  for (const bad of [
    "=v",
    "k",
    "k v=1",
    "k=v w",
    "k=-v",
    "k=v-",
    "-k=v",
    "a/b/c=d",
    "k=v\nx=y",
    "k=v,x=y",
    "k=$(id)",
    "k='v'",
    "A.com/k=v",
    "k=" + "v".repeat(64),
    "x".repeat(64) + "=v",
  ]) {
    assert.equal(validSelector(bad), false, JSON.stringify(bad));
  }
});

test("readSettings reads the standard profile and falls back to defaults", () => {
  const s = readSettings(
    "server:\n  retention: 30d\n  nodeSelector:\n    disk: ssd\n  persistentVolume:\n    size: 20Gi\nalertmanager:\n  enabled: true\n",
    "standard",
  );
  assert.deepEqual(s, {
    retentionDays: 30,
    nodeSelector: "disk=ssd",
    alertmanager: true,
    volumeSize: "20Gi",
  });
  assert.deepEqual(readSettings("", "standard"), {
    retentionDays: 7,
    nodeSelector: "",
    alertmanager: false,
    volumeSize: "",
  });
});

test("readSettings: full profile has alertmanager and reads its own paths", () => {
  const s = readSettings(
    "prometheus:\n  prometheusSpec:\n    retention: 3d\n    nodeSelector: {a: b}\n    storageSpec:\n      volumeClaimTemplate:\n        spec:\n          resources:\n            requests:\n              storage: 50Gi\n",
    "full",
  );
  assert.equal(s.retentionDays, 3);
  assert.equal(s.nodeSelector, "a=b");
  assert.equal(s.volumeSize, "50Gi");
  assert.equal(s.alertmanager, true);
});

test("readSettings: a retention that is not N days falls back to 7", () => {
  for (const r of ["2w", "d", "-3d", "3d4h", "abc"]) {
    assert.equal(
      readSettings(`server:\n  retention: ${r}\n`, "standard").retentionDays,
      7,
      r,
    );
  }
});

test("applySettings refuses retention outside 1-365 or not whole", () => {
  for (const d of [0, -1, 366, 1.5, NaN, Infinity]) {
    assert.throws(
      () => applySettings("", "standard", { ...base, retentionDays: d }),
      /Retention/,
      String(d),
    );
  }
  assert.doesNotThrow(() =>
    applySettings("", "standard", { ...base, retentionDays: 365 }),
  );
});

test("applySettings refuses a selector that is not key=value", () => {
  for (const bad of ["x", "a b=c", "a=b\nc: d"]) {
    assert.throws(
      () => applySettings("", "standard", { ...base, nodeSelector: bad }),
      /node selector/,
    );
  }
});

test("applySettings writes the standard profile and keeps what the user set", () => {
  const out = applySettings("# mine\nextra: {x: 1}\n", "standard", {
    ...base,
    nodeSelector: "disk=ssd",
    alertmanager: true,
  });
  assert.match(out, /# mine/);
  const o = parse(out);
  assert.equal(o.extra.x, 1);
  assert.equal(o.server.retention, "14d");
  assert.deepEqual(o.server.nodeSelector, { disk: "ssd" });
  assert.deepEqual(o["kube-state-metrics"].nodeSelector, { disk: "ssd" });
  assert.equal(o.alertmanager.enabled, true);
  assert.equal(o.alertmanager.persistence.enabled, false);
});

test("applySettings: alertmanager off removes its selector; an empty selector removes the old one", () => {
  const out = applySettings(
    "alertmanager:\n  enabled: true\n  nodeSelector: {a: b}\nserver:\n  nodeSelector: {a: b}\n",
    "standard",
    base,
  );
  const o = parse(out);
  assert.equal(o.alertmanager.enabled, false);
  assert.equal(o.alertmanager.nodeSelector, undefined);
  assert.equal(o.server.nodeSelector, undefined);
});

test("applySettings does not clobber existing alertmanager persistence", () => {
  const o = parse(
    applySettings(
      "alertmanager:\n  persistence:\n    enabled: true\n",
      "standard",
      { ...base, alertmanager: true },
    ),
  );
  assert.equal(o.alertmanager.persistence.enabled, true);
});

test("applySettings writes the volume size only where the release already has a volume", () => {
  const without = parse(
    applySettings("", "standard", { ...base, volumeSize: "30Gi" }),
  );
  assert.equal(without.server.persistentVolume, undefined);
  const withVol = parse(
    applySettings("server:\n  persistentVolume:\n    size: 8Gi\n", "standard", {
      ...base,
      volumeSize: "30Gi",
    }),
  );
  assert.equal(withVol.server.persistentVolume.size, "30Gi");
});

test("applySettings full profile", () => {
  const o = parse(
    applySettings("", "full", {
      ...base,
      retentionDays: 5,
      nodeSelector: "k=v",
    }),
  );
  assert.equal(o.prometheus.prometheusSpec.retention, "5d");
  assert.deepEqual(o.prometheus.prometheusSpec.nodeSelector, { k: "v" });
  assert.deepEqual(o.alertmanager.alertmanagerSpec.nodeSelector, { k: "v" });
});

test("a selector value never becomes YAML structure", () => {
  const out = applySettings("", "standard", { ...base, nodeSelector: "k=v" });
  assert.deepEqual(parse(out).server.nodeSelector, { k: "v" });
});

test("settings survive a write then a read", () => {
  const s: StackSettings = {
    retentionDays: 21,
    nodeSelector: "zone=a",
    alertmanager: true,
    volumeSize: "",
  };
  assert.deepEqual(
    readSettings(applySettings("", "standard", s), "standard"),
    s,
  );
});
