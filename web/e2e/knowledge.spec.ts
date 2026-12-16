// Knowledge bases: a user keeps a base of their own, deposits files in it
// from the page and follows their indexing. The files go to a personal
// WebDAV location of the user, which the development server runs.

import AxeBuilder from "@axe-core/playwright";
import { expect, test, type Page } from "@playwright/test";
import { signIn, signInNextAs } from "./helpers";

/** The new pages hold no serious or critical violation of WCAG 2.2 AA. */
async function expectAccessible(page: Page, name: string) {
  const results = await new AxeBuilder({ page }).withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"]).analyze();
  const blocking = results.violations.filter((v) => v.impact === "serious" || v.impact === "critical");
  expect(blocking.map((v) => `${v.id}: ${v.nodes.map((n) => JSON.stringify(n.target)).join(", ")}`), name).toEqual([]);
}

interface WebDAV {
  url: string;
  username: string;
  password: string;
}

test("a user deposits files in a knowledge base of their own", async ({ page }) => {
  const control = process.env.E2E_CONTROL_URL;
  if (!control) throw new Error("E2E_CONTROL_URL is not set: the global setup did not start the server");
  const dav = (await (await page.request.get(`${control}/webdav`)).json()) as WebDAV;

  await signInNextAs(page, `kim.${Date.now()}@exemple.fr`);
  try {
    await signIn(page);

    // The files of a personal base go to a personal location.
    await page.getByRole("link", { name: "Mes emplacements" }).first().click();
    const location = `WebDAV des bases ${Date.now()}`;
    const creation = page.locator("details", { hasText: "Nouvel emplacement WebDAV" });
    await creation.getByText("Nouvel emplacement WebDAV").click();
    await creation.getByLabel("Nom affiché").fill(location);
    await creation.getByLabel("URL de la racine réservée à lightness").fill(dav.url);
    await creation.getByLabel("Utilisateur").fill(dav.username);
    await creation.getByLabel("Mot de passe").fill(dav.password);
    await creation.getByRole("button", { name: "Créer l'emplacement" }).click();
    await expect(page.getByRole("status")).toContainText("enregistré");

    await page.getByRole("link", { name: "Mes bases de connaissances" }).first().click();
    await expect(page.getByRole("heading", { name: "Mes bases de connaissances" })).toBeVisible();
    await expectAccessible(page, "liste des bases");

    const newBase = page.locator("details", { hasText: "Nouvelle base" });
    await newBase.getByText("Nouvelle base").click();
    await newBase.getByLabel("Nom").fill("Mes procédures");
    await newBase.getByLabel("Description").fill("Les procédures de l'équipe.");
    await newBase.getByLabel("Emplacement des fichiers déposés").selectOption({ label: location });
    await newBase.getByRole("button", { name: "Créer la base" }).click();

    await expect(page.getByRole("heading", { name: "Mes procédures" })).toBeVisible();
    await expect(page.locator(".notice").first()).toContainText("Base « Mes procédures » enregistrée");

    // A file the base reads, and one it refuses.
    await page.getByLabel("Fichiers").setInputFiles([
      { name: "guide.md", mimeType: "text/markdown", buffer: Buffer.from("# Guide\n\n## Démarrage\n\nLancez la commande zanzibar.\n") },
      { name: "photo.png", mimeType: "image/png", buffer: Buffer.from("pas une image") },
    ]);
    await page.getByRole("button", { name: "Déposer" }).click();

    const progress = page.locator("[data-knowledge-progress]");
    await expect(progress).toContainText("Non déposé : photo.png");
    await expect(progress).toContainText("Formats acceptés");

    // The accepted file was deposited: the page shows it once reloaded, and
    // its indexing ends without anybody waiting on the page.
    await expect(async () => {
      await page.reload();
      await expect(page.locator("tr", { hasText: "guide.md" })).toContainText("Indexé", { timeout: 1_000 });
    }).toPass({ timeout: 20_000 });

    await expect(page.locator("tr", { hasText: "guide.md" })).toContainText("Fichier déposé");
    await expectAccessible(page, "page d'une base");

    // A new version with the same name replaces it.
    await page.getByLabel("Fichiers").setInputFiles([
      { name: "guide.md", mimeType: "text/markdown", buffer: Buffer.from("# Guide\n\nLancez quetzal.\n") },
    ]);
    await page.getByRole("button", { name: "Déposer" }).click();
    await page.waitForLoadState("load");
    await expect(page.locator("tbody tr")).toHaveCount(1);

    await page.locator("tr", { hasText: "guide.md" }).getByRole("button", { name: "Retirer guide.md" }).click();
    await expect(page.locator(".notice").first()).toContainText("Document retiré");
    await expect(page.getByText("Aucun document.")).toBeVisible();

    await page.getByRole("button", { name: "Supprimer la base" }).click();
    await expect(page.getByRole("status")).toContainText("Base « Mes procédures » supprimée");
    await expect(page.getByText("Aucune base de connaissances.")).toBeVisible();
  } finally {
    await signInNextAs(page);
  }
});
