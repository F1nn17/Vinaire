import assert from "node:assert/strict";
import test from "node:test";
import { aclArgs } from "./images/redisAcl.ts";

// Roadmap Phase 73: the user name is put into a shell script, so only a plain word may get there.

test("aclArgs builds the fixed script around the validated user", () => {
  const [sh, c, script] = aclArgs("redis-server", "REDIS_PASSWORD", "app_user");
  assert.equal(sh, "sh");
  assert.equal(c, "-c");
  assert.match(script, /^set -e\n/);
  assert.ok(script.includes('"$REDIS_PASSWORD"'));
  assert.ok(script.includes("user app_user on #%s"));
  assert.ok(
    script.endsWith(
      'exec docker-entrypoint.sh redis-server --appendonly yes --aclfile "$f"',
    ),
  );
  assert.ok(aclArgs("valkey-server", "P", "u")[2].includes("valkey-server"));
});

test("aclArgs refuses a user name that could carry shell", () => {
  for (const evil of [
    "",
    "A",
    "1a",
    "a b",
    "a;rm -rf /",
    "a$(id)",
    "a`id`",
    "a'b",
    "a\nb",
    "a-b",
    "a".repeat(32),
  ]) {
    assert.throws(
      () => aclArgs("redis-server", "P", evil),
      /not a valid ACL user name/,
      JSON.stringify(evil),
    );
  }
});
