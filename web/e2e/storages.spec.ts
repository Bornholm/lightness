// Personal storage locations: a user adds their own WebDAV service, checks
// it, picks it for a new workspace and saves a file there. The development
// server runs the WebDAV service over HTTPS on the loopback address and
// admits that address, as LIGHTNESS_USER_STORAGE_ALLOWED_HOSTS would.

import { expect, test } from "@playwright/test";
import { DEMO_MODEL, pickModel, published, saveStatus, send, signIn, signInNextAs, openCreation } from "./helpers";

interface WebDAV {
  url: string;
  username: string;
  password: string;
}

test("a user keeps their own WebDAV location and works on it", async ({ page }) => {
  const control = process.env.E2E_CONTROL_URL;
  if (!control) throw new Error("E2E_CONTROL_URL is not set: the global setup did not start the server");
  const dav = (await (await page.request.get(`${control}/webdav`)).json()) as WebDAV;

  // An account of its own: the locations of the other tests stay as they are.
  await signInNextAs(page, `dora.${Date.now()}@exemple.fr`);
  try {
    await signIn(page);
    await page.getByRole("link", { name: "Stockage" }).first().click();
    await expect(page.getByRole("heading", { name: "Mes emplacements" })).toBeVisible();

    const name = `Mon WebDAV ${Date.now()}`;
    const creation = page.locator("details", { hasText: "Nouvel emplacement WebDAV" });
    await creation.getByText("Nouvel emplacement WebDAV").click();
    await creation.getByLabel("Nom affiché").fill(name);
    await creation.getByLabel("URL de la racine réservée à lightness").fill(dav.url);
    await creation.getByLabel("Utilisateur").fill(dav.username);
    await creation.getByLabel("Mot de passe").fill(dav.password);
    await creation.getByRole("button", { name: "Créer l'emplacement" }).click();
    await expect(page.getByRole("status")).toContainText(`Emplacement « ${name} » enregistré`);

    // The password never comes back to the page.
    expect(await page.content()).not.toContain(dav.password);
    const card = page.locator("section.card", { hasText: name });
    await card.getByText("Modifier").click();
    await expect(card.getByLabel("Mot de passe")).toHaveValue("");
    await expect(card.getByLabel("Mot de passe")).toHaveAttribute("placeholder", "Inchangé si vide");

    await card.getByRole("button", { name: "Lancer le diagnostic" }).click();
    await expect(page.getByRole("status")).toContainText("réussi");

    // The home page offers it under its own group.
    await page.getByRole("link", { name: "Workspaces" }).first().click();
    await expect(page.locator('optgroup[label="Proposés par l\'administrateur"] option')).not.toHaveCount(0);
    await expect(page.locator('optgroup[label="Mes emplacements"] option', { hasText: name })).toHaveCount(1);

    await openCreation(page);
    await page.getByLabel("Nom", { exact: true }).fill("Sur mon WebDAV");
    await page.getByLabel("Emplacement de stockage").selectOption({ label: name });
    await pickModel(page, page.getByRole("combobox", { name: "Modèle LLM" }), DEMO_MODEL);
    await page.getByRole("button", { name: "Créer le workspace" }).click();
    await page.waitForURL(/\/w\/[0-9a-f-]+/);
    await expect(saveStatus(page)).toHaveText(/Enregistré · révision 1/);
    const id = new URL(page.url()).pathname.split("/")[2]!;

    await send(page, "écris notes.md: sur mon propre stockage");
    await expect.poll(() => published(page, id, "notes.md")).toBe("sur mon propre stockage\n");
  } finally {
    await signInNextAs(page);
  }
});
