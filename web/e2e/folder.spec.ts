// The folder of a workspace on a location with readable files: the files
// appear there under their real names, and what someone changes there, as
// in Nextcloud, comes back with « Synchroniser ». The WebDAV service of the
// development server stands in for Nextcloud.

import { expect, request as playwrightRequest, test } from "@playwright/test";
import { DEMO_MODEL, openTerminal, pickModel, published, saveStatus, signIn, signInNextAs, openCreation } from "./helpers";

interface WebDAV {
  url: string;
  username: string;
  password: string;
}

test("the files of a workspace live in its folder and come back from it", async ({ page }) => {
  const control = process.env.E2E_CONTROL_URL;
  if (!control) throw new Error("E2E_CONTROL_URL is not set: the global setup did not start the server");
  const dav = (await (await page.request.get(`${control}/webdav`)).json()) as WebDAV;
  // The WebDAV server has a certificate of its own, as a person's Nextcloud
  // would through its client.
  const remote = await playwrightRequest.newContext({
    ignoreHTTPSErrors: true,
    httpCredentials: { username: dav.username, password: dav.password },
  });
  const fileURL = (folder: string, path: string) => `${dav.url.replace(/\/$/, "")}/${[...folder.split("/"), ...path.split("/")].map(encodeURIComponent).join("/")}`;

  await signInNextAs(page, `flora.${Date.now()}@exemple.fr`);
  try {
    await signIn(page);
    await page.getByRole("link", { name: "Stockage" }).first().click();

    const location = `Nuage ${Date.now()}`;
    const creation = page.locator("details", { hasText: "Nouvel emplacement WebDAV" });
    await creation.getByText("Nouvel emplacement WebDAV").click();
    await creation.getByLabel("Nom affiché").fill(location);
    await creation.getByLabel("URL de la racine réservée à lightness").fill(dav.url);
    await creation.getByLabel("Utilisateur").fill(dav.username);
    await creation.getByLabel("Mot de passe").fill(dav.password);
    await expect(creation.getByLabel("Fichiers lisibles et synchronisés")).toBeChecked();
    await creation.getByRole("button", { name: "Créer l'emplacement" }).click();
    await expect(page.getByRole("status")).toContainText(`Emplacement « ${location} » enregistré`);

    // D-01: a sub-folder chosen at creation, the name of the workspace
    // turned into a slug with a short identifier.
    await page.getByRole("link", { name: "Workspaces" }).first().click();
    await openCreation(page);
    await page.getByLabel("Nom", { exact: true }).fill("Rapport final");
    await page.getByLabel("Emplacement de stockage").selectOption({ label: location });
    await page.getByLabel("Dossier").fill("Projets/Été 2026");
    await pickModel(page, page.getByRole("combobox", { name: "Modèle LLM" }), DEMO_MODEL);
    await page.getByRole("button", { name: "Créer le workspace" }).click();
    await page.waitForURL(/\/w\/[0-9a-f-]+/);
    await expect(saveStatus(page)).toHaveText(/Enregistré · révision 1/);
    const id = new URL(page.url()).pathname.split("/")[2]!;

    const described = await (await page.request.get(`${new URL(page.url()).origin}/api/workspaces/${id}`)).json();
    const folder: string = described.workspace.folder;
    expect(folder).toMatch(/^projets\/ete-2026\/rapport-final-[a-z0-9]{6}$/);
    expect(described.workspace.synced).toBe(true);

    // D-02: a file of the workspace under its real name in the folder.
    await openTerminal(page);
    const command = page.getByRole("textbox", { name: /Commande/ });
    await command.fill("echo 'version lightness' > 'notes de réunion.md' && echo fait");
    await command.press("Enter");
    await expect(page.getByRole("log", { name: "Sortie du terminal" })).toContainText("fait");
    await expect(saveStatus(page)).toHaveText(/Enregistré · révision 2/);
    await expect.poll(async () => (await remote.get(fileURL(folder, "notes de réunion.md"))).text()).toBe("version lightness\n");

    // D-03: changed and added in the folder, back with « Synchroniser ».
    expect((await remote.put(fileURL(folder, "notes de réunion.md"), { data: "version du nuage\n" })).ok()).toBeTruthy();
    expect((await remote.put(fileURL(folder, "ajouté là-bas.md"), { data: "ajout\n" })).ok()).toBeTruthy();

    await page.getByRole("button", { name: "Synchroniser" }).click();
    await expect(page.getByRole("status").filter({ hasText: "2 changements sont revenus" })).toBeVisible();
    await expect.poll(() => published(page, id, "notes de réunion.md")).toBe("version du nuage\n");
    await expect.poll(() => published(page, id, "ajouté là-bas.md")).toBe("ajout\n");

    // D-04: changed on both sides, nothing lost.
    expect((await remote.put(fileURL(folder, "notes de réunion.md"), { data: "nuage 2\n" })).ok()).toBeTruthy();
    await command.fill("echo 'lightness 2' > 'notes de réunion.md' && echo refait");
    await command.press("Enter");
    await expect(page.getByRole("log", { name: "Sortie du terminal" })).toContainText("refait");
    await expect.poll(() => published(page, id, "notes de réunion.md")).toBe("lightness 2\n");

    await page.getByRole("button", { name: "Synchroniser" }).click();
    const copy = `notes de réunion (${location}).md`;
    await expect(page.getByRole("alert").filter({ hasText: "a changé des deux côtés" })).toContainText(copy);
    await expect.poll(() => published(page, id, copy)).toBe("nuage 2\n");
    await expect.poll(() => published(page, id, "notes de réunion.md")).toBe("lightness 2\n");
    await expect.poll(async () => (await remote.get(fileURL(folder, "notes de réunion.md"))).text()).toBe("lightness 2\n");
    await expect.poll(async () => (await remote.get(fileURL(folder, copy))).text()).toBe("nuage 2\n");

    // Nested directories of the workspace replaced in the folder by a file
    // of the same name: one synchronisation brings it.
    await command.fill("mkdir -p plan/sous && echo 'étape' > plan/sous/a.md && echo rangé");
    await command.press("Enter");
    await expect(page.getByRole("log", { name: "Sortie du terminal" })).toContainText("rangé");
    await expect.poll(async () => (await remote.get(fileURL(folder, "plan/sous/a.md"))).text()).toBe("étape\n");

    expect((await remote.delete(`${fileURL(folder, "plan")}/`)).ok()).toBeTruthy();
    expect((await remote.put(fileURL(folder, "plan"), { data: "un plan à plat\n" })).ok()).toBeTruthy();

    await page.getByRole("button", { name: "Synchroniser" }).click();
    await expect.poll(() => published(page, id, "plan")).toBe("un plan à plat\n");
  } finally {
    await remote.dispose();
    await signInNextAs(page);
  }
});
