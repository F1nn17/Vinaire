import { expect, test } from "@playwright/test";
import { signIn, violations } from "./axe";

// Roadmap Phase 145: the node terminal with a shell open, in a real browser — axe, and the keyboard's
// way out of it. Needs an sshd on a node, so it runs only in scripts/e2e-node-terminal.sh (E2E_BROWSER=1).
const TOKEN = process.env.E2E_TOKEN ?? "";
const USER = process.env.E2E_SSH_USER ?? "";
const PASSWORD = process.env.E2E_SSH_PASSWORD ?? "";

test.describe("the node terminal with a shell open", () => {
  test.skip(!TOKEN || !USER, "needs the node terminal stand");

  test("has no WCAG A/AA violations and can be left by keyboard", async ({
    page,
  }) => {
    test.setTimeout(120_000);
    await signIn(page, TOKEN);
    await page.goto("/nodes/terminal");
    await page.getByLabel("Username").fill(USER);
    await page.getByLabel("Sign in with").selectOption("password");
    await page.getByLabel("Password", { exact: true }).fill(PASSWORD);
    await page.getByRole("button", { name: "Check server key" }).click();
    await page
      .getByRole("button", { name: "The key matches — connect" })
      .click();

    const rows = page.locator(".xterm-rows");
    await expect(rows).toContainText("$", { timeout: 30_000 });
    // the shell has the keyboard: what is typed reaches it, Tab included
    await page.keyboard.type("echo vina$((40+2))\n");
    await expect(rows).toContainText("vina42");
    await page.keyboard.press("Tab");
    await expect(page.locator(".xterm-helper-textarea")).toBeFocused();

    expect(await violations(page)).toEqual([]);

    await page.keyboard.press("Control+m");
    const disconnect = page.getByRole("button", { name: "Disconnect" });
    await expect(disconnect).toBeFocused();
    await page.keyboard.press("Enter");
    await expect(
      page.getByRole("button", { name: "Check server key" }),
    ).toBeVisible();
  });
});
