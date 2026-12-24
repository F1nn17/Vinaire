import { expect, test } from "@playwright/test";
import { violations } from "./axe";

// Roadmap Phase 138: an automated accessibility check (axe-core, the WCAG 2.1 A and AA rules) of the main
// screens with real cluster data, in both themes. It finds what a machine can find — names of controls,
// labels, contrast, roles — not whether a screen is usable with a screen reader. Same setup as smoke.spec.ts.
const TOKEN = process.env.E2E_TOKEN ?? "";

const screens = [
  "/",
  "/topology",
  "/nodes",
  "/nodes/terminal",
  "/workloads",
  "/workloads?tab=pods",
  "/instances",
  "/configmaps",
  "/secrets",
  "/storage",
  "/network",
  "/namespaces",
  "/projects",
  "/access-control",
  "/resources",
  "/marketplace",
  "/metrics-stack",
  "/dashboards",
  "/gitops",
  "/logging",
  "/clusters",
  "/security",
  "/audit",
  "/settings",
];

test.describe("accessibility of the main screens", () => {
  test.skip(!TOKEN, "E2E_TOKEN not set — requires a real cluster + token");

  for (const theme of ["dark", "light"] as const) {
    test(`no WCAG A/AA violations, ${theme} theme`, async ({
      page,
      context,
      baseURL,
    }) => {
      test.setTimeout(420_000);
      await context.addCookies([
        { name: "vinaire_theme", value: theme, url: baseURL! },
      ]);
      const found: Record<string, unknown> = {};
      const check = async (name: string) => {
        const v = await violations(page);
        if (v.length) found[name] = v;
      };

      await page.goto("/login");
      await check("/login");
      await page.getByLabel("Kubernetes ServiceAccount token").fill(TOKEN);
      await page.getByRole("button", { name: "Sign in" }).click();
      await expect(page).toHaveURL(new URL("/", baseURL).href);

      for (const path of screens) {
        await page.goto(path);
        await check(path);
      }
      expect(found).toEqual({});
    });
  }
});
