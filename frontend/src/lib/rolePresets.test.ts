import assert from "node:assert/strict";
import test from "node:test";
import { accountNameFor, bindCommands, rolePresets } from "./rolePresets.ts";

// Roadmap Phase 81d: the account name must agree with the backend's oidcbroker.AccountName.

test("accountNameFor lower-cases and collapses odd characters", () => {
  assert.equal(accountNameFor("Alice"), "oidc-alice");
  assert.equal(
    accountNameFor("John.Smith@Example.com"),
    "oidc-john-smith-example-com",
  );
  assert.equal(accountNameFor("  --a__b--  "), "oidc-a-b");
  assert.equal(accountNameFor("!!!"), "oidc-user");
  assert.equal(accountNameFor(""), "oidc-user");
});

test("accountNameFor is bounded and never ends in a dash", () => {
  const n = accountNameFor("a".repeat(100));
  assert.equal(n, "oidc-" + "a".repeat(40));
  const cut = accountNameFor("a".repeat(39) + "-bbb");
  assert.ok(!cut.endsWith("-"));
  assert.match(accountNameFor("Ünï cödé"), /^oidc-[a-z0-9-]+$/);
});

test("every preset except cluster-admin binds only the chart's roles, and none binds cluster-admin silently", () => {
  for (const p of rolePresets) {
    const cmds = bindCommands(p, "oidc-bob", "vinaire-users", "vinaire");
    if (p.id === "cluster-admin") {
      assert.equal(p.dangerous, true);
      assert.deepEqual(cmds, [
        "kubectl create clusterrolebinding oidc-bob-cluster-admin --clusterrole=cluster-admin --serviceaccount=vinaire-users:oidc-bob",
      ]);
    } else {
      assert.ok(!p.dangerous);
      assert.equal(cmds.length, p.roles.length);
      for (const c of cmds)
        assert.ok(!c.includes("--clusterrole=cluster-admin"), c);
    }
  }
});

test("bindCommands uses the chart's prefix", () => {
  const reader = rolePresets.find((p) => p.id === "reader")!;
  assert.deepEqual(bindCommands(reader, "oidc-a", "ns", "rel-vinaire"), [
    "kubectl create clusterrolebinding oidc-a-reader --clusterrole=rel-vinaire-reader --serviceaccount=ns:oidc-a",
  ]);
  assert.ok(
    bindCommands(reader, "oidc-a", "ns")[0].includes(
      "--clusterrole=vinaire-reader",
    ),
  );
});

test("'read only' really is only the reader role", () => {
  assert.deepEqual(rolePresets.find((p) => p.id === "reader")!.roles, [
    "reader",
  ]);
});
