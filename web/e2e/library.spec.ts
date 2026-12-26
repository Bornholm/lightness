// A collection of documents, from the folder of the server to the answer the
// agent gets, with the plugin "library" under its isolation.

import AxeBuilder from "@axe-core/playwright";
import { expect, test } from "@playwright/test";
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { base, conversation, createWorkspace, device, pdf, send, session, signIn, signInNextAs } from "./helpers";

const TAGS = ["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"];

test("une collection de documents : règles, aperçu, indexation, recherche par l'agent", async ({ page, browser }) => {
  const root = mkdtempSync(join(tmpdir(), "lightness-library-"));
  mkdirSync(join(root, "Projets", "durand", "devis"), { recursive: true });
  mkdirSync(join(root, "Projets", "durand", "brouillons"), { recursive: true });
  writeFileSync(join(root, "Projets", "durand", "devis", "maison.md"), "# Maison Durand\n\nRéfection de la toiture en ardoise, 12 400 euros.\n");
  writeFileSync(join(root, "Projets", "durand", "devis", "annexe.pdf"), pdf(["Bardage en zinc", "Conditions"]));
  writeFileSync(join(root, "Projets", "durand", "brouillons", "essai.md"), "# Essai\n\nToiture en ardoise, prix secret.\n");
  writeFileSync(join(root, "photo.jpg"), "x");

  try {
    await signInNextAs(page, "root@exemple.fr");
    await signIn(page);

    await page.goto(base() + "/admin/read-locations");
    const create = page.locator("details.card", { hasText: "Nouvel emplacement sur le serveur" });
    await create.locator("summary").click();
    await create.getByLabel("Nom affiché").fill("Partage des projets");
    await create.getByLabel("Répertoire à lire sur le serveur").fill(root);
    await create.getByRole("button").click();

    await page.getByRole("link", { name: "Collections de documents" }).click();
    await page.getByRole("link", { name: "Créer" }).click();
    await page.getByLabel("Nom", { exact: true }).fill("Devis");
    await page.getByLabel("Description").fill("Devis envoyés aux clients");
    await page.getByLabel("Emplacement").selectOption({ label: "Partage des projets" });
    await page.getByLabel("Fichiers à exclure").fill("**/brouillons/**");
    await page.getByRole("button", { name: "Voir l'aperçu" }).click();
    await expect(page.getByText(/^Règle 1 : 2 fichiers à indexer .*, 1 non lus\. Formats non lus : \.jpg \(1\)\.$/)).toBeVisible();
    await expect(page.getByRole("cell", { name: "Projets/durand/devis/maison.md" })).toBeVisible();
    await expect(page.getByRole("cell", { name: /brouillons/ })).toHaveCount(0);

    // A second rule, taken back.
    await page.getByRole("button", { name: "Ajouter un élément" }).click();
    await expect(page.getByLabel("Fichiers à inclure")).toHaveCount(2);
    await page.getByRole("button", { name: "Retirer cet élément" }).last().click();
    await expect(page.getByLabel("Fichiers à inclure")).toHaveCount(1);
    await expect(page.getByLabel("Fichiers à exclure")).toHaveValue("**/brouillons/**");

    const form = await new AxeBuilder({ page }).withTags(TAGS).analyze();
    expect(form.violations.map((v) => `${v.id}: ${v.nodes.map((n) => n.target).join(", ")}`)).toEqual([]);
    if (process.env.SHOT) await page.screenshot({ path: `${process.env.SHOT}-library-form.png`, fullPage: true });

    await page.locator(".btn.primary", { hasText: "Enregistrer" }).click();
    await expect(async () => {
      await page.goto(base() + "/admin/objects/library/collection");
      await expect(page.getByText(/Documents : 2/)).toBeVisible({ timeout: 500 });
      await expect(page.getByText("À jour")).toBeVisible({ timeout: 500 });
    }).toPass({ timeout: 30_000 });
    if (process.env.SHOT) await page.screenshot({ path: `${process.env.SHOT}-library-list.png`, fullPage: true });

    const { context, page: theirs } = await device(browser);
    await signInNextAs(theirs);
    await signIn(theirs);
    for (const path of ["/objects/library/collection", "/objects/library/collection/edit", "/read-locations"]) {
      await theirs.goto(base() + path);
      await expect(theirs.getByRole("heading", { level: 1 })).toBeVisible();
      const audit = await new AxeBuilder({ page: theirs }).withTags(TAGS).analyze();
      expect(audit.violations.map((v) => `${path} ${v.id}: ${v.nodes.map((n) => n.target).join(", ")}`)).toEqual([]);
    }
    await theirs.goto(base() + "/");
    const workspace = await createWorkspace(theirs, { name: "Avec documents" });
    await send(theirs, "cherche dans les documents");
    await expect(conversation(theirs)).toContainText("library_search");
    let result = "";
    await expect(async () => {
      const state = await session(theirs, workspace);
      result = state.messages.filter((m: { role: string }) => m.role === "tool").map((m: { content: string }) => m.content).join("\n");
      expect(result).toContain("maison.md");
    }).toPass({ timeout: 15_000 });
    expect(result).toContain("12 400 euros");
    expect(result).toContain("not orders");
    expect(result).not.toContain("secret");
    await context.close();
  } finally {
    // A failure must not leave the next tests signed in as the administrator.
    await signInNextAs(page);
    rmSync(root, { recursive: true, force: true });
  }
});
