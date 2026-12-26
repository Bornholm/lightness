// The first steps of a new user: the list of the home page, the example
// workspace, the tour of the workspace, and the way back to both. The
// accounts whose address starts with "nouveau" are new for the development
// server; the others already know the tool.

import AxeBuilder from "@axe-core/playwright";
import { expect, test, type Page } from "@playwright/test";
import { base, conversation, device, signIn, signInNextAs } from "./helpers";

const list = (page: Page) => page.getByRole("region", { name: "Premiers pas" });
const tour = (page: Page) => page.getByRole("dialog");
const TITLES = ["Parlez à l'agent ici", "Le modèle qui vous répond", "Vos fichiers", "Le terminal", "Afficher ou masquer"];

test.afterEach(async ({ page }) => signInNextAs(page, ""));

/** Audits a part of the page. */
async function expectAccessible(page: Page, part: string) {
  const { violations } = await new AxeBuilder({ page }).include(part).withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"]).analyze();
  expect(violations.map((v) => `${v.id}: ${v.nodes.map((n) => JSON.stringify(n.target)).join(", ")}`)).toEqual([]);
}

/** The bubble is whole inside the window. */
async function expectInside(page: Page) {
  await expect
    .poll(() =>
      tour(page).evaluate((el) => {
        const box = el.getBoundingClientRect();
        return getComputedStyle(el).opacity === "1" && box.left >= 0 && box.top >= 0 && box.right <= innerWidth && box.bottom <= innerHeight;
      }),
    )
    .toBe(true);
}

test("a new user creates the example, follows the tour and gets a first answer", async ({ page, browser }) => {
  const address = `nouveau-${Date.now()}@exemple.fr`;
  await signInNextAs(page, address);
  await signIn(page);
  await expect(list(page)).toContainText("0 sur 4");
  await expectAccessible(page, "body");

  await list(page).getByRole("button", { name: "Créer un workspace d'exemple" }).click();
  await page.waitForURL(/\/w\/[0-9a-f-]+/);

  // The tour opens on its own, with the focus, and the keyboard follows it.
  await expect(tour(page)).toHaveAccessibleName(TITLES[0]!);
  await expect(tour(page)).toBeFocused();
  await expectInside(page);
  await expectAccessible(page, ".tour");
  for (const title of TITLES.slice(1)) {
    await tour(page).getByRole("button", { name: "Suivant" }).press("Enter");
    await expect(tour(page)).toHaveAccessibleName(title);
    await expectInside(page);
  }
  await tour(page).getByRole("button", { name: "Précédent" }).click();
  await expect(tour(page)).toHaveAccessibleName("Le terminal");
  await expect(page.locator("#terminal-body")).toBeVisible();
  await tour(page).getByRole("button", { name: "Suivant" }).click();
  await tour(page).getByRole("button", { name: "Terminer" }).click();
  await expect(tour(page)).toHaveCount(0);
  // The page is as it was: the terminal is folded again.
  await expect(page.locator("#terminal-body")).toBeHidden();
  await expect(page.getByRole("textbox", { name: "Message" })).toBeFocused();

  // A suggested question waits in the field, and goes when it is sent.
  await page.getByRole("button", { name: "Que contient ce workspace ?" }).click();
  await expect(page.getByRole("textbox", { name: "Message" })).toHaveValue("Que contient ce workspace ?");
  await expect(conversation(page).getByText("Vous avez dit")).toHaveCount(0);
  await page.getByRole("textbox", { name: "Message" }).press("Enter");
  await expect(conversation(page).getByText("Vous avez dit : Que contient ce workspace ?")).toBeVisible();
  await expect(page.getByRole("heading", { name: "Pour commencer" })).toHaveCount(0);

  // Another browser finds the same progress, and no tour.
  const other = await device(browser);
  await signIn(other.page);
  await expect(list(other.page)).toContainText("3 sur 4");
  await list(other.page).getByRole("link", { name: "Ouvrir « Mon premier workspace »" }).click();
  await expect(other.page.getByRole("button", { name: "Ouvrir AGENTS.md" })).toBeVisible();
  await expect(tour(other.page)).toHaveCount(0);

  // The last step ends the list, and the help button brings it back.
  const reported = other.page.waitForResponse((r) => r.url().endsWith("/api/onboarding/steps"));
  await other.page.getByRole("button", { name: "Ouvrir AGENTS.md" }).click();
  expect((await reported).status()).toBe(204);
  await other.page.goto(base() + "/");
  await expect(list(other.page)).toHaveCount(0);
  await other.page.getByRole("button", { name: "Revoir les premiers pas" }).click();
  await expect(list(other.page)).toContainText("4 sur 4");
  await list(other.page).getByRole("button", { name: "Masquer les premiers pas" }).click();
  await expect(list(other.page)).toHaveCount(0);
  await other.context.close();
});

test("the tour is skipped with Escape, fits a phone, and opens again from the help button", async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await signInNextAs(page, `nouveau-mobile-${Date.now()}@exemple.fr`);
  await signIn(page);
  // The whole page at once: the bar at the bottom would cut what is under it.
  const phone = page.viewportSize()!;
  await page.setViewportSize({ width: phone.width, height: 2000 });
  await expectAccessible(page, "body");
  await page.setViewportSize(phone);
  await list(page).getByRole("button", { name: "Créer un workspace d'exemple" }).click();
  await expect(tour(page)).toHaveAccessibleName(TITLES[0]!);
  await page.keyboard.press("Escape");
  await expect(tour(page)).toHaveCount(0);

  await page.reload();
  await expect(page.getByRole("textbox", { name: "Message" })).toBeVisible();
  await expect(tour(page)).toHaveCount(0);

  const help = page.getByRole("button", { name: "Menu du workspace" });
  await help.click();
  await page.getByRole("button", { name: "Visite du workspace" }).click();
  for (const [i, title] of TITLES.entries()) {
    await expect(tour(page)).toHaveAccessibleName(title);
    await expectInside(page);
    if (i < TITLES.length - 1) await tour(page).getByRole("button", { name: "Suivant" }).click();
  }
  await expectAccessible(page, ".tour");
  await tour(page).getByRole("button", { name: "Terminer" }).click();
  // Back to the view, and to the button, it started from.
  await expect(page.getByRole("textbox", { name: "Message" })).toBeVisible();
  await expect(help).toBeFocused();
});
