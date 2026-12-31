// Google Drive, from the client an administrator declares to the card of a
// user. The accounts of Google are out of reach here: the Go tests link one.

import AxeBuilder from "@axe-core/playwright";
import { expect, test } from "@playwright/test";
import { base, device, signIn, signInNextAs } from "./helpers";

const rules = ["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"];

test("Google Drive : client de l'instance et compte à relier", async ({ page, browser }) => {
  await signInNextAs(page, "root@exemple.fr");
  await signIn(page);
  await page.goto(base() + "/admin/read-locations");

  const card = page.locator("#google-drive");
  await card.getByLabel("Identifiant du client").fill("client.apps.exemple.fr");
  await card.getByLabel("Secret du client").first().fill("secret-de-test");
  if (process.env.SHOT) await page.screenshot({ path: `${process.env.SHOT}-admin.png`, fullPage: true });
  await card.getByRole("button", { name: "Enregistrer" }).click();
  await expect(card.getByText("Activé", { exact: true })).toBeVisible();

  try {
    const admin = await new AxeBuilder({ page }).withTags(rules).analyze();
    expect(admin.violations.map((v) => `${v.id}: ${v.nodes.map((n) => n.target).join(", ")}`)).toEqual([]);

    const { context, page: theirs } = await device(browser);
    await signInNextAs(theirs);
    await signIn(theirs);
    await theirs.goto(base() + "/read-locations");
    await expect(theirs.getByRole("link", { name: "Connecter mon Google Drive" })).toBeVisible();
    const user = await new AxeBuilder({ page: theirs }).withTags(rules).analyze();
    expect(user.violations.map((v) => `${v.id}: ${v.nodes.map((n) => n.target).join(", ")}`)).toEqual([]);
    if (process.env.SHOT) await theirs.screenshot({ path: `${process.env.SHOT}-user.png`, fullPage: true });

    // Workspaces need the right to write, which has its own consent.
    await theirs.goto(base() + "/storages");
    await expect(theirs.getByRole("link", { name: "Autoriser l'écriture dans mon Drive" })).toBeVisible();
    await expect(theirs.getByText("Nouvel emplacement Google Drive")).toHaveCount(0);
    const storages = await new AxeBuilder({ page: theirs }).withTags(rules).analyze();
    expect(storages.violations.map((v) => `${v.id}: ${v.nodes.map((n) => n.target).join(", ")}`)).toEqual([]);
    if (process.env.SHOT) await theirs.screenshot({ path: `${process.env.SHOT}-storages.png`, fullPage: true });
    await context.close();
  } finally {
    await page.goto(base() + "/admin/read-locations");
    await card.getByText("Retirer Google Drive", { exact: true }).first().click();
    await card.getByRole("button", { name: "Retirer Google Drive" }).click();
    await expect(card.getByText("Désactivé", { exact: true })).toBeVisible();
  }
});
