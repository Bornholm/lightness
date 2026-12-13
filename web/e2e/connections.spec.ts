// Personal connections to MCP servers. The development server declares
// "notes", which asks each user for their own key, and "forge", which asks
// each user to link their own OAuth account, for nora@exemple.fr and
// omar@exemple.fr only.

import { expect, test, type Page } from "@playwright/test";
import { base, createWorkspace, device, signIn, signInNextAs } from "./helpers";

async function run(page: Page, line: string) {
  const command = page.getByRole("textbox", { name: /Commande/ });
  await command.fill(line);
  await command.press("Enter");
}

const output = (page: Page) => page.getByRole("log", { name: "Sortie du terminal" });

test("a personal key in « Mes connexions », then the command in the terminal; another user without a key is refused", async ({ browser, page }) => {
  const errors: string[] = [];
  page.on("pageerror", (err) => errors.push(err.message));

  await signInNextAs(page, "nora@exemple.fr");
  try {
    await signIn(page);
    const id = await createWorkspace(page, { name: `Connexions ${Date.now()}` });

    // The tab says the tools wait for a connection, and the command says
    // where to give it.
    await expect(page.getByRole("status").filter({ hasText: "attendent votre connexion personnelle" })).toContainText("Notes personnelles");
    await run(page, "notes search --query facture");
    await expect(output(page)).toContainText('no personal key for the MCP server "Notes personnelles" (reauth_required)');
    await expect(output(page)).toContainText('"Mes connexions" (/connections)');

    await page.goto(base() + "/connections");
    await expect(page.getByRole("heading", { name: "Mes connexions" })).toBeVisible();
    const card = page.locator("section.card", { hasText: "Notes personnelles" });
    await expect(card).toContainText("Aucune clé");
    await expect(card).toContainText("la clé personnelle de l'utilisateur dans l'en-tête Authorization");
    await card.getByLabel("Clé personnelle").fill("notes-demo-1");
    await card.getByRole("button", { name: "Enregistrer la clé" }).click();
    await expect(page.getByRole("status").first()).toContainText("Clé enregistrée pour « Notes personnelles »");
    // The key never comes back to the page: the help of the server names
    // the demonstration keys, the field stays empty.
    await expect(page.locator("section.card", { hasText: "Notes personnelles" }).getByLabel("Nouvelle clé")).toHaveValue("");
    expect(await page.content()).not.toContain('value="notes-demo-1"');

    await page.locator("section.card", { hasText: "Notes personnelles" }).getByRole("button", { name: "Tester" }).click();
    await expect(page.getByRole("status").first()).toContainText("réussie");

    await page.goto(`${base()}/w/${id}`);
    await run(page, "notes search --query facture | grep title");
    await expect(output(page)).toContainText('"title": "Facture 2026-001"');

    // Omar, of the same role, has no key: the key of nora is not his.
    const other = await device(browser);
    try {
      await signInNextAs(other.page, "omar@exemple.fr");
      await signIn(other.page);
      await createWorkspace(other.page, { name: `Sans clé ${Date.now()}` });
      await run(other.page, "notes search --query facture");
      await expect(output(other.page)).toContainText("no personal key");
      await expect(output(other.page)).not.toContainText("Facture 2026-001");
    } finally {
      await other.context.close();
    }

    // Removed, the key is no longer sent.
    await page.goto(base() + "/connections");
    await page.locator("section.card", { hasText: "Notes personnelles" }).getByRole("button", { name: "Retirer la clé" }).click();
    await expect(page.getByRole("status").first()).toContainText("Clé retirée");
  } finally {
    await signInNextAs(page);
  }

  expect(errors).toEqual([]);
});

test("an OAuth account linked from « Mes connexions » serves the command of the terminal", async ({ page }) => {
  await signInNextAs(page, "nora@exemple.fr");
  try {
    await signIn(page);
    await page.goto(base() + "/connections");
    const card = page.locator("section.card", { hasText: "Forge de démonstration" });
    await expect(card).toContainText("Compte non relié");
    await card.getByRole("link", { name: "Relier mon compte" }).click();
    await expect(page.getByRole("status").first()).toContainText("Compte relié pour « Forge de démonstration »");
    await expect(page.locator("section.card", { hasText: "Forge de démonstration" })).toContainText("Compte relié");

    await page.goto(base() + "/");
    await createWorkspace(page, { name: `Forge ${Date.now()}` });
    await run(page, "forge search --query contrat | grep title");
    await expect(output(page)).toContainText('"title": "Contrat de maintenance"');

    await page.goto(base() + "/connections");
    await page.locator("section.card", { hasText: "Forge de démonstration" }).getByRole("button", { name: "Délier le compte" }).click();
    await expect(page.getByRole("status").first()).toContainText("Compte délié");
  } finally {
    await signInNextAs(page);
  }
});
