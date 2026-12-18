// Sign-out sits at the bottom of the activity bar, as an icon alone, on the
// pages of the server and in the workspace. On a narrow screen the bar runs
// along the bottom, and the button stays at its end.

import { expect, test } from "@playwright/test";
import { createWorkspace, signIn } from "./helpers";

const signOut = (page: import("@playwright/test").Page) =>
  page.getByRole("navigation", { name: /Sections|Vues du workspace/ }).getByRole("button", { name: "Se déconnecter" });

test("sign-out leaves the title bar for the activity bar, and signs out", async ({ page }) => {
  await signIn(page);

  await expect(page.locator(".titlebar").getByRole("button", { name: "Se déconnecter" })).toHaveCount(0);
  const button = signOut(page);
  await expect(button).toBeVisible();
  await expect(button).toHaveText("");

  await createWorkspace(page, { name: `Sortie ${Date.now()}` });
  await expect(signOut(page)).toBeVisible();

  await signOut(page).click();
  await page.waitForURL(/\/login/);
  await page.goto(new URL("/", page.url()).toString());
  await expect(page.getByRole("link", { name: /Continuer avec/ })).toBeVisible();
});

test("on a narrow screen, sign-out stays at the end of the bottom bar", async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 800 });
  await signIn(page);

  const button = signOut(page);
  await expect(button).toBeInViewport();

  const bar = (await page.getByRole("navigation", { name: "Sections" }).boundingBox())!;
  const box = (await button.boundingBox())!;
  expect(box.x + box.width).toBeGreaterThan(bar.x + bar.width - 2);
});
