import { expect, test, type Page } from "@playwright/test";
import { signIn, violations } from "./axe";

// Roadmap Phase 145: the dialogs, on a real cluster with the integration fixtures
// (backend/integration/testdata/manifests.yaml). Each is opened, checked with axe, walked with Tab,
// closed with Escape — and the focus must come back to the button that opened it. Nothing is confirmed,
// so nothing in the cluster changes.
const TOKEN = process.env.E2E_TOKEN ?? "";

const ns = "vinaire-ci-test";
const deployment = `/workloads/deployments/detail?namespace=${ns}&name=demo-deployment`;

const dialogs: { at: string; open: string; tab?: string }[] = [
  { at: deployment, open: "Scale" },
  { at: deployment, open: "Restart rollout" },
  { at: deployment, open: "Delete" },
  { at: `/namespaces/detail?name=${ns}`, open: "Delete namespace" },
  { at: "node", open: "Cordon" },
  { at: "node", open: "Drain" },
  { at: "node", open: "Edit labels" },
  { at: "node", open: "Edit taints" },
  { at: "node", open: "Delete node" },
  { at: "/access-control", tab: "RoleBindings", open: "Bind a role" },
  { at: "/clusters", open: "Add cluster" },
  { at: "/configmaps", open: "Create" },
];

// the focus is inside the dialog on top
const focusInDialog = (page: Page) =>
  page.evaluate(() =>
    [...document.querySelectorAll('[role="dialog"]')]
      .at(-1)!
      .contains(document.activeElement),
  );

test.describe("dialogs", () => {
  test.skip(!TOKEN, "E2E_TOKEN not set — requires a real cluster + token");

  test("have no WCAG A/AA violations and work from the keyboard", async ({
    page,
  }) => {
    test.setTimeout(420_000);
    await signIn(page, TOKEN);
    const name = process.env.E2E_NODE_NAME ?? "k3d-vinaire-ci-server-0";

    const found: Record<string, unknown> = {};
    let at = "";
    for (const d of dialogs) {
      const path =
        d.at === "node"
          ? `/nodes/detail?name=${encodeURIComponent(name)}`
          : d.at;
      if (path !== at) {
        await page.goto(path);
        at = path;
      }
      const what = `${d.at}: ${d.open}`;
      if (d.tab)
        await page.getByRole("button", { name: d.tab, exact: true }).click();
      const opener = page.getByRole("button", { name: d.open, exact: true });
      await opener.focus();
      await page.keyboard.press("Enter");
      const dialog = page.getByRole("dialog");
      await expect(dialog, what).toBeVisible();
      await expect(dialog, what).toHaveAccessibleName(/./);
      expect(await focusInDialog(page), `${what}: focus moved in`).toBe(true);

      const v = await violations(page);
      if (v.length) found[what] = v;

      for (let i = 0; i < 6; i++) {
        await page.keyboard.press(i % 2 ? "Shift+Tab" : "Tab");
        expect(await focusInDialog(page), `${what}: focus stays`).toBe(true);
      }
      await page.keyboard.press("Escape");
      await expect(dialog, what).toHaveCount(0);
      await expect(opener, `${what}: focus returns`).toBeFocused();
    }
    expect(found).toEqual({});
  });
});
