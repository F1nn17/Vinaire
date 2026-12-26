import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import { closedHint } from "./closedReason.ts";

const same = (s: string) => s;

test("a stream closed for the person's rights is explained, in both languages", () => {
  const ru = JSON.parse(
    readFileSync(new URL("./i18n/dict/ru.json", import.meta.url), "utf8"),
  );
  for (const reason of ["rights-revoked", "rights-unverifiable"]) {
    const hint = closedHint(`\r\n[session closed: ${reason}]\r\n`, same);
    assert.ok(hint, reason);
    assert.ok(ru[hint], `no Russian for: ${hint}`);
  }
});

test("other reasons and ordinary output are left alone", () => {
  assert.equal(closedHint("[session closed: idle-timeout]", same), "");
  assert.equal(
    closedHint("app says [session closed: rights-revoked]", same),
    "",
  );
});
