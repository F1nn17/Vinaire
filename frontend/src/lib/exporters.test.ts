import assert from "node:assert/strict";
import test from "node:test";
import {
  exporterKindOf,
  exporterRelease,
  exporterValues,
  guessSecret,
  guessService,
  scrapeFlavorOf,
  validateExporter,
  type ExporterInput,
} from "./dashboards/exporters.ts";

// Roadmap Phase 74b: the values of a Marketplace chart are built from what was found in the cluster; a password is never read,
// only the name of the Secret and the key.

const input = (o: Partial<ExporterInput> = {}): ExporterInput =>
  ({
    kind: "postgresql",
    instance: { namespace: "db" },
    service: "pg",
    port: "5432",
    user: "app",
    database: "app",
    secret: "pg",
    secretKey: "password",
    redisUser: "",
    ...o,
  }) as unknown as ExporterInput;

test("exporterKindOf knows only two applications", () => {
  assert.equal(exporterKindOf("postgresql"), "postgresql");
  assert.equal(exporterKindOf("redis"), "redis");
  assert.equal(exporterKindOf("minio"), null);
});

test("validateExporter accepts a good form and rejects each bad field", () => {
  assert.deepEqual(validateExporter(input()), {});
  assert.ok(validateExporter(input({ service: "Bad_Name" })).service);
  assert.ok(validateExporter(input({ port: "70000" })).port);
  assert.ok(validateExporter(input({ port: "80a" })).port);
  assert.ok(validateExporter(input({ user: "a;b" })).user);
  assert.ok(validateExporter(input({ database: "" })).database);
  assert.ok(validateExporter(input({ secret: "" })).secret);
  assert.ok(validateExporter(input({ secretKey: "a/b" })).secretKey);
});

test("a Redis exporter needs a Secret only when the instance has a password", () => {
  assert.deepEqual(
    validateExporter(
      input({
        kind: "redis",
        secret: "",
        secretKey: "",
        user: "",
        database: "",
      }),
    ),
    {},
  );
  assert.ok(
    validateExporter(input({ kind: "redis", secret: "r", secretKey: "" }))
      .secretKey,
  );
  assert.ok(
    validateExporter(
      input({ kind: "redis", secret: "", secretKey: "", redisUser: "a b" }),
    ).redisUser,
  );
});

test("exporterRelease is a short, valid Helm release name", () => {
  assert.equal(exporterRelease("postgresql", "My_DB"), "my-db-pg-exporter");
  const long = exporterRelease("redis", "x".repeat(80));
  assert.ok(long.length <= 53 && !long.endsWith("-"));
});

test("scrapeFlavorOf picks annotations or a ServiceMonitor", () => {
  assert.deepEqual(scrapeFlavorOf(undefined), { kind: "annotations" });
  assert.deepEqual(
    scrapeFlavorOf({
      operatorFound: true,
      prometheus: { service: "prometheus-server" },
    }),
    { kind: "annotations" },
  );
  assert.deepEqual(
    scrapeFlavorOf({
      operatorFound: true,
      prometheus: { service: "kps-prometheus" },
    }),
    {
      kind: "servicemonitor",
      release: "kube-prometheus-stack",
    },
  );
  assert.deepEqual(
    scrapeFlavorOf({
      operatorFound: true,
      release: "mon",
      prometheus: { service: "x" },
    }),
    {
      kind: "servicemonitor",
      release: "mon",
    },
  );
});

test("exporterValues names the Secret, never carries a password", () => {
  const y = exporterValues(input(), { kind: "annotations" });
  assert.match(y, /host: pg\.db\.svc\.cluster\.local/);
  assert.match(y, /passwordSecret:\n\s+name: pg\n\s+key: password/);
  assert.match(y, /prometheus\.io\/scrape: "true"/);
  assert.match(y, /prometheus\.io\/port: "9187"/);
  const r = exporterValues(
    input({ kind: "redis", secret: "", secretKey: "", port: "6379" }),
    { kind: "servicemonitor", release: "kps" },
  );
  assert.match(r, /redisAddress: redis:\/\/pg\.db\.svc\.cluster\.local:6379/);
  assert.ok(!/auth:/.test(r));
  assert.match(r, /release: kps/);
});

test("guessService and guessSecret prefer the exact names", () => {
  assert.equal(guessService("pg", ["pg-hl", "pg-rw", "pg"]), "pg");
  assert.equal(guessService("pg", ["other", "pg-rw"]), "pg-rw");
  assert.equal(guessService("pg", ["pg-hl", "pg-x"]), "pg-x");
  assert.equal(guessService("pg", []), "");
  const s = [
    { name: "sh.helm.release.v1.pg.v1", keys: ["password"] },
    { name: "misc", keys: ["password"] },
    { name: "pg-app", keys: ["password"] },
  ];
  assert.equal(guessSecret("pg", s)?.name, "pg-app");
  assert.equal(guessSecret("zz", s)?.name, "misc");
  assert.equal(guessSecret("zz", s, true), undefined);
});
