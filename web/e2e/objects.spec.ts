// The objects of a plugin, from the form to what its background job says of
// them, with the example plugin "inventory" and a directory of the server.

import AxeBuilder from "@axe-core/playwright";
import { expect, test } from "@playwright/test";
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { base, signIn, signInNextAs } from "./helpers";

test("un inventaire : aperçu, enregistrement, tâche et suivi", async ({ page }) => {
  const root = mkdtempSync(join(tmpdir(), "lightness-objects-"));
  mkdirSync(join(root, "Projets"));
  writeFileSync(join(root, "Projets", "devis été.odt"), "x".repeat(2048));
  writeFileSync(join(root, "Projets", "notes.md"), "bonjour");
  writeFileSync(join(root, "racine.txt"), "x");

  try {
    await signInNextAs(page, "root@exemple.fr");
    await signIn(page);

    await page.goto(base() + "/admin/read-locations");
    const create = page.locator("details.card", { hasText: "Nouvel emplacement local-server" });
    await create.locator("summary").click();
    await create.getByLabel("Nom affiché").fill("Partage de test");
    await create.getByLabel("Répertoire à lire sur le serveur").fill(root);
    await create.getByRole("button").click();

    await page.getByRole("link", { name: "Inventaires" }).click();
    await page.getByRole("link", { name: "Créer" }).click();
    await page.getByLabel("Nom", { exact: true }).fill("Les projets");
    await page.getByLabel("Fichiers à compter").fill("../ailleurs/**");
    await page.getByLabel("Emplacement", { exact: true }).selectOption({ label: "Partage de test" });
    await page.locator(".btn.primary", { hasText: "Enregistrer" }).click();
    await expect(page.getByText("Un motif est refusé.")).toBeVisible();

    await page.getByLabel("Fichiers à compter").fill("Projets/**");
    await page.getByRole("button", { name: "Voir l'aperçu" }).click();
    await expect(page.getByText("2 fichiers retenus sur 3.")).toBeVisible();
    await expect(page.getByRole("cell", { name: "Projets/devis été.odt" })).toBeVisible();

    const form = await new AxeBuilder({ page }).withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"]).analyze();
    expect(form.violations.map((v) => `${v.id}: ${v.nodes.map((n) => n.target).join(", ")}`)).toEqual([]);
    if (process.env.SHOT) await page.screenshot({ path: `${process.env.SHOT}-form.png`, fullPage: true });

    await page.locator(".btn.primary", { hasText: "Enregistrer" }).click();
    await expect(page.getByText("« Les projets » est enregistré.")).toBeVisible();

    // The job starts by itself. The page does not refresh alone.
    await expect(async () => {
      await page.goto(base() + "/admin/objects/inventory/inventory");
      await expect(page.getByText("Fichiers : 2")).toBeVisible({ timeout: 500 });
    }).toPass({ timeout: 15_000 });
    await expect(page.getByText("À jour")).toBeVisible();

    const list = await new AxeBuilder({ page }).withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"]).analyze();
    expect(list.violations.map((v) => `${v.id}: ${v.nodes.map((n) => n.target).join(", ")}`)).toEqual([]);
    if (process.env.SHOT) await page.screenshot({ path: `${process.env.SHOT}-list.png`, fullPage: true });

    // A root that went away keeps the last count, and says so.
    rmSync(root, { recursive: true });
    await page.getByRole("button", { name: "Synchroniser" }).click();
    await expect(async () => {
      await page.goto(base() + "/admin/objects/inventory/inventory");
      await expect(page.getByText("Le dernier compte est gardé.")).toBeVisible({ timeout: 500 });
    }).toPass({ timeout: 15_000 });
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
});
