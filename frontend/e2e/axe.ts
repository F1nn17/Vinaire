import AxeBuilder from "@axe-core/playwright";
import { expect, type Page } from "@playwright/test";

// What a11y.spec.ts, dialogs.spec.ts and nodeterminal.spec.ts share: the sign-in and the axe run
// (the WCAG 2.1 A and AA rules).
export async function violations(page: Page) {
  // the screen with its data, not its skeleton
  await page.waitForLoadState("networkidle").catch(() => {});
  await expect(page.getByText("Loading…")).toHaveCount(0);
  const { violations } = await new AxeBuilder({ page })
    .withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa"])
    .exclude("nextjs-portal") // the dev server's own indicator, not part of the app
    .analyze();
  return violations.map((v) => ({
    rule: v.id,
    at: v.nodes
      .slice(0, 3)
      .map((n) => `${n.target.join(" ")} ${n.html.slice(0, 120)}`),
    count: v.nodes.length,
  }));
}

export async function signIn(page: Page, token: string) {
  await page.goto("/login");
  await page.getByLabel("Kubernetes ServiceAccount token").fill(token);
  await page.getByRole("button", { name: "Sign in" }).click();
  await expect(page).toHaveURL(/\/$/);
}
