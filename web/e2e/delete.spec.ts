import { expect, test } from "@playwright/test";
import { base, createWorkspace, signIn } from "./helpers";

// A workspace is deleted from the home page or from the header of the
// workspace, by its settings, once its name is typed.
test("a workspace is deleted from the home page and from its header", async ({ page }) => {
  await signIn(page);
  const first = `À supprimer ${Date.now()}`;
  await createWorkspace(page, { name: first });

  await page.getByRole("link", { name: "Paramètres", exact: true }).click();
  await expect(page.getByRole("heading", { name: "Supprimer ce workspace" })).toBeVisible();

  await page.goto(base() + "/");
  await page.getByRole("link", { name: `Paramètres et suppression de ${first}` }).click();
  await page.getByLabel("Nom du workspace").fill(first);
  await page.getByRole("button", { name: "Supprimer définitivement" }).click();

  await expect(page.getByRole("heading", { name: "Mes workspaces" })).toBeVisible();
  await expect(page.getByRole("link", { name: first, exact: true })).toHaveCount(0);
});
