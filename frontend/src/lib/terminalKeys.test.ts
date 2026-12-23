import assert from "node:assert/strict";
import { test } from "node:test";
import { isPasteShortcut } from "./terminalKeys.ts";

const key = (
  code: string,
  mods: Partial<Record<"ctrlKey" | "metaKey" | "altKey", boolean>> = {},
) => ({ code, ctrlKey: false, metaKey: false, altKey: false, ...mods });

test("Ctrl+V, Ctrl+Shift+V and Cmd+V paste", () => {
  assert.equal(isPasteShortcut(key("KeyV", { ctrlKey: true })), true);
  assert.equal(isPasteShortcut(key("KeyV", { metaKey: true })), true);
});

test("everything else stays with the shell", () => {
  assert.equal(isPasteShortcut(key("KeyV")), false);
  assert.equal(isPasteShortcut(key("KeyC", { ctrlKey: true })), false);
  assert.equal(
    isPasteShortcut(key("KeyV", { ctrlKey: true, altKey: true })),
    false,
  );
});
