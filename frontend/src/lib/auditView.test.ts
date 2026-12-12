import test from "node:test";
import assert from "node:assert/strict";
import { detailsRepeatName, whoDetails } from "./auditView.ts";

test("a record with a stable identity and a Kubernetes account shows both", () => {
  assert.equal(
    whoDetails({
      identity: "Ivan Petrov",
      subject: "oidc:0123456789abcdef",
      kubernetesUser: "system:serviceaccount:ns:oidc-ivan",
    }),
    "oidc:0123456789abcdef · k8s: system:serviceaccount:ns:oidc-ivan",
  );
});

test("a record with only the stable identity shows it alone", () => {
  assert.equal(
    whoDetails({ identity: "Ivan", subject: "oidc:aa" }),
    "oidc:aa",
  );
});

test("an old record without the new fields shows nothing extra", () => {
  assert.equal(whoDetails({ identity: "alice" }), "");
  assert.equal(whoDetails({ identity: "alice", subject: "" }), "");
});

test("two people with the same name are told apart by the second line", () => {
  const a = whoDetails({ identity: "Ivan Petrov", subject: "oidc:aaaa" });
  const b = whoDetails({ identity: "Ivan Petrov", subject: "oidc:bbbb" });
  assert.notEqual(a, b);
});

test("a token session, named by its own hash, does not repeat it", () => {
  assert.equal(
    detailsRepeatName({ identity: "token:ab", subject: "token:ab" }),
    true,
  );
  assert.equal(
    detailsRepeatName({ identity: "Ivan", subject: "oidc:ab" }),
    false,
  );
  assert.equal(detailsRepeatName({ identity: "alice" }), false);
});
