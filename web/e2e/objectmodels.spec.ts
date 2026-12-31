// A collection of documents kept to some models: the administrator says which,
// the user turns it on under the message, and the models follow.

import AxeBuilder from "@axe-core/playwright";
import { expect, test } from "@playwright/test";
import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { base, conversation, createWorkspace, device, send, signIn, signInNextAs } from "./helpers";

const TAGS = ["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"];

test("une collection réservée à un modèle limite le choix, jusqu'à la remise à zéro", async ({ page, browser }) => {
  const root = mkdtempSync(join(tmpdir(), "lightness-models-"));
  writeFileSync(join(root, "offre.md"), "# Offre\n\nRéfection de la toiture en ardoise.\n");

  try {
    await signInNextAs(page, "root@exemple.fr");
    await signIn(page);

    await page.goto(base() + "/admin/read-locations");
    const create = page.locator("details.card", { hasText: "Nouvel emplacement sur le serveur" });
    await create.locator("summary").click();
    await create.getByLabel("Nom affiché").fill("Partage confidentiel");
    await create.getByLabel("Répertoire à lire sur le serveur").fill(root);
    await create.getByRole("button").click();

    await page.goto(base() + "/admin/objects/library/collection/edit");
    await page.getByLabel("Nom", { exact: true }).fill("Appels d'offres");
    await page.getByLabel("Description").fill("Appels d'offres en cours");
    await page.getByLabel("Emplacement").selectOption({ label: "Partage confidentiel" });
    await page.getByLabel("Réserver à certains modèles").check();
    await page.locator(".btn.primary", { hasText: "Enregistrer" }).click();
    await expect(page.getByText("Ajoutez un modèle au moins")).toBeVisible();
    const spare = await page.locator("#known-models option", { hasText: "Modèle d'appoint" }).getAttribute("value");
    await page.getByLabel("Ajouter un modèle autorisé").fill(spare!);
    const audit = await new AxeBuilder({ page }).withTags(TAGS).analyze();
    expect(audit.violations.map((v) => `${v.id}: ${v.nodes.map((n) => n.target).join(", ")}`)).toEqual([]);
    if (process.env.SHOT) await page.screenshot({ path: `${process.env.SHOT}-form.png`, fullPage: true });
    await page.locator(".btn.primary", { hasText: "Enregistrer" }).click();
    await expect(page.getByText("Réservé à Modèle d'appoint.")).toBeVisible();

    const { context, page: theirs } = await device(browser);
    await signInNextAs(theirs);
    await signIn(theirs);
    await createWorkspace(theirs, { name: "Réponse" });
    const model = theirs.getByRole("combobox", { name: "Modèle" });
    await expect(model).toHaveValue(/Modèle de démonstration/);

    const open = theirs.getByRole("button", { name: /^Collections de documents/ });
    await open.click();
    const box = theirs.getByRole("checkbox", { name: /Appels d'offres/ });
    await expect(box).not.toBeChecked();
    if (process.env.SHOT) await theirs.screenshot({ path: `${process.env.SHOT}-off.png` });
    await box.click();
    await expect(box).toBeChecked();
    await expect(model).toHaveValue(/Modèle d'appoint/);
    await expect(theirs.getByText(/Le modèle est maintenant « Modèle d'appoint »/)).toBeVisible();
    await expect(open).toHaveAccessibleName(/choix du modèle limité/);
    if (process.env.SHOT) await theirs.screenshot({ path: `${process.env.SHOT}-on.png` });
    const picker = await new AxeBuilder({ page: theirs }).withTags(TAGS).analyze();
    expect(picker.violations.map((v) => `${v.id}: ${v.nodes.map((n) => n.target).join(", ")}`)).toEqual([]);

    await theirs.keyboard.press("Escape");
    await expect(box).toBeHidden();
    await expect(open).toBeFocused();
    await model.click();
    await expect(theirs.getByRole("option")).toHaveCount(1);
    await theirs.keyboard.press("Escape");

    await send(theirs, "cherche dans les documents");
    await expect(conversation(theirs)).toContainText("library_search");
    await expect(theirs.getByRole("button", { name: "Envoyer", exact: true })).toBeVisible();

    // Turned off, what was read still counts.
    await open.click();
    await box.click();
    await expect(box).not.toBeChecked();
    await expect(theirs.getByText(/La conversation contient des extraits de « Appels d'offres »/)).toBeVisible();
    await theirs.setViewportSize({ width: 390, height: 844 });
    if (process.env.SHOT) await theirs.screenshot({ path: `${process.env.SHOT}-held.png` });
    // The page settles a moment after the change of size.
    await expect(async () => {
      const list = (await theirs.locator("#object-list").boundingBox())!;
      expect(list.x).toBeGreaterThanOrEqual(0);
      expect(list.x + list.width).toBeLessThanOrEqual(390);
    }).toPass({ timeout: 5_000 });
    await theirs.keyboard.press("Escape");

    await send(theirs, "/reset");
    await expect(theirs.getByText("L'agent repart de zéro.")).toBeVisible();
    await expect(open).not.toHaveAccessibleName(/limité/);
    await model.click();
    await expect(theirs.getByRole("option")).toHaveCount(2);
    await context.close();
  } finally {
    // The collection would show in the workspaces of the next tests.
    await page.goto(base() + "/admin/objects/library/collection");
    const card = page.locator("section.card", { hasText: "Appels d'offres" });
    if (await card.count()) await card.getByRole("button", { name: "Supprimer" }).click();
    await signInNextAs(page);
    rmSync(root, { recursive: true, force: true });
  }
});
