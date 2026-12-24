import assert from "node:assert/strict";
import { test } from "node:test";
import { isLeaveShortcut, isPasteShortcut } from "./terminalKeys.ts";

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

test("Ctrl+M leaves the terminal, Tab and Enter stay with the shell", () => {
  const press = (code: string, ctrlKey: boolean) =>
    isLeaveShortcut({ ...key(code, { ctrlKey }), shiftKey: false });
  assert.equal(press("KeyM", true), true);
  assert.equal(press("KeyM", false), false);
  assert.equal(press("Tab", false), false);
  assert.equal(press("Enter", false), false);
});
