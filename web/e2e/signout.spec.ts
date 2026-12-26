// Sign-out is at the foot of the sidebar on a wide screen, as an icon alone,
// and on the page of the account on a phone.

import { expect, test } from "@playwright/test";
import { base, signIn } from "./helpers";

test("sign-out at the foot of the sidebar", async ({ page }) => {
  await signIn(page);

  const button = page.locator(".sidebar").getByRole("button", { name: "Se déconnecter" });
  await expect(button).toBeInViewport();
  await expect(button).toHaveText("");
  await button.click();
  await page.waitForURL(/\/login/);
  await page.goto(base() + "/");
  await expect(page.getByRole("link", { name: /Continuer avec/ })).toBeVisible();
});

test("on a phone, the account leads to the other pages, the theme and sign-out", async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 800 });
  await signIn(page);

  await page.getByRole("navigation", { name: "Navigation du bas" }).getByRole("link", { name: "Compte" }).click();
  await expect(page.getByRole("heading", { name: "Compte" })).toBeVisible();
  await expect(page.getByRole("main").getByRole("link", { name: /Connexions/ })).toBeVisible();

  await page.emulateMedia({ colorScheme: "light" });
  const theme = page.getByRole("group", { name: "Thème" });
  await expect(theme.getByRole("button", { name: "Système" })).toHaveAttribute("aria-pressed", "true");
  await theme.getByRole("button", { name: "Sombre" }).click();
  await expect(page.locator("html")).toHaveAttribute("data-theme", "dark");
  await page.reload();
  await expect(theme.getByRole("button", { name: "Sombre" })).toHaveAttribute("aria-pressed", "true");
  await theme.getByRole("button", { name: "Système" }).click();
  await expect(page.locator("html")).toHaveAttribute("data-theme", "light");

  await page.getByRole("main").getByRole("button", { name: "Se déconnecter" }).click();
  await page.waitForURL(/\/login/);
});

test("without script, the creation form opens from its link", async ({ browser }) => {
  const context = await browser.newContext({ javaScriptEnabled: false });
  const page = await context.newPage();
  await signIn(page);
  const create = page.getByRole("button", { name: "Créer le workspace" });
  await expect(create).toBeHidden();
  await page.getByRole("link", { name: "Nouveau workspace" }).click();
  await expect(create).toBeVisible();
  await page.getByRole("link", { name: "Annuler" }).click();
  await expect(create).toBeHidden();
  await context.close();
});
