// The workspace page in a real browser, against the development server: a
// fake identity provider signs alice@exemple.fr in, and a fake model answers
// "écris <fichier>: <texte>" with a write_file call.

import { expect, test, type Page } from "@playwright/test";

const base = () => {
  const url = process.env.E2E_BASE_URL;
  if (!url) throw new Error("E2E_BASE_URL is not set: the global setup did not start the server");
  return url;
};

async function signIn(page: Page) {
  await page.goto(base() + "/");
  await page.getByRole("link", { name: /Continuer avec/ }).click();
  await expect(page.getByRole("heading", { name: "Mes workspaces" })).toBeVisible();
}

async function createWorkspace(page: Page, name: string): Promise<string> {
  await page.getByLabel("Nom", { exact: true }).fill(name);
  await page.getByLabel("Modèle LLM").selectOption({ label: "Modèle de démonstration · Fournisseur de démonstration" });
  await page.getByRole("button", { name: "Créer le workspace" }).click();
  await page.waitForURL(/\/w\/[0-9a-f-]+/);
  return new URL(page.url()).pathname.split("/")[2];
}

const saveStatus = (page: Page) => page.locator("[data-save]");
const conversation = (page: Page) => page.getByRole("log", { name: "Conversation" });
const fileRow = (page: Page, path: string) => page.getByRole("button", { name: `Ouvrir ${path}` });

async function send(page: Page, text: string) {
  const box = page.getByRole("textbox", { name: "Message" });
  await box.fill(text);
  await box.press("Enter");
}

/** The content of a file in the published revision, read from the server. */
async function published(page: Page, id: string, path: string): Promise<string | null> {
  const session = await page.request.get(`${base()}/api/workspaces/${id}/session?holder=e2e-check`);
  expect(session.ok()).toBeTruthy();
  const entry = (await session.json()).manifest[path];
  if (!entry) return null;
  const blob = await page.request.get(`${base()}/api/workspaces/${id}/blobs/${entry.sha256}`);
  return await blob.text();
}

test("chat, files and terminal of a workspace", async ({ page }) => {
  const errors: string[] = [];
  page.on("pageerror", (err) => errors.push(err.message));

  await signIn(page);
  const id = await createWorkspace(page, `Essai ${Date.now()}`);

  await expect(saveStatus(page)).toHaveText(/Enregistré · révision 1/);
  await expect(page.getByRole("combobox", { name: "Modèle" })).toHaveValue(/.+/);

  // The agent writes a file: it shows up, and is published.
  await send(page, "écris notes.md: bonjour");
  await expect(fileRow(page, "notes.md")).toBeVisible();
  await expect(conversation(page).getByText("write_file", { exact: true })).toBeVisible();
  await expect(conversation(page).locator(".tool-status").first()).toHaveText("ok");
  await expect(saveStatus(page)).toHaveText(/Enregistré · révision 2/);
  expect(await published(page, id, "notes.md")).toBe("bonjour\n");

  // After a reload, the conversation and the file are back (STO-05).
  await page.reload();
  await expect(conversation(page).getByText("écris notes.md: bonjour")).toBeVisible();
  await expect(fileRow(page, "notes.md")).toBeVisible();
  await expect(saveStatus(page)).toHaveText(/Enregistré · révision 2/);

  // The user changes the file by hand.
  await fileRow(page, "notes.md").click();
  const editor = page.getByRole("textbox", { name: "Contenu de notes.md" });
  await expect(editor).toHaveValue("bonjour\n");
  await editor.fill("version humaine\n");
  await page.getByRole("button", { name: "Enregistrer", exact: true }).click();
  await expect(saveStatus(page)).toHaveText(/Enregistré · révision 3/);
  expect(await published(page, id, "notes.md")).toBe("version humaine\n");

  // AC-06: the agent knows the version it wrote, not the user's. Its
  // overwrite is refused and the recent version stays, in the shell and on
  // the server.
  await send(page, "écris notes.md: écrasé");
  const second = conversation(page).locator(".tool").nth(1);
  await expect(second.locator(".tool-status")).toHaveText("erreur");
  await second.locator("summary").click();
  // The agent is told to read the file again (variant "Conflit de fichier").
  await expect(second).toContainText("changed since it was read: read it again before changing it");
  await expect(page.getByRole("button", { name: "Stop" })).toBeDisabled();
  await expect(saveStatus(page)).toHaveText(/Enregistré · révision 3/);
  expect(await published(page, id, "notes.md")).toBe("version humaine\n");
  await page.getByRole("button", { name: "Fermer", exact: true }).click();
  await fileRow(page, "notes.md").click();
  await expect(page.getByRole("textbox", { name: "Contenu de notes.md" })).toHaveValue("version humaine\n");

  // The terminal runs in the same shell, as the user.
  const command = page.getByRole("textbox", { name: /Commande/ });
  await command.fill("ls -l && echo terminal > t.txt");
  await command.press("Enter");
  const output = page.getByRole("log", { name: "Sortie du terminal" });
  await expect(output).toContainText("notes.md");
  await expect(fileRow(page, "t.txt")).toBeVisible();
  await expect(saveStatus(page)).toHaveText(/Enregistré · révision 4/);
  expect(await published(page, id, "t.txt")).toBe("terminal\n");

  // Uploads, text and binary, are the user's.
  const binary = Buffer.from([0, 1, 2, 0xff, 0xfe, 0x80, 10]);
  await page.locator('input[type="file"]').setInputFiles([
    { name: "donnees.csv", mimeType: "text/csv", buffer: Buffer.from("a;b\n1;2\n") },
    { name: "image.bin", mimeType: "application/octet-stream", buffer: binary },
  ]);
  await expect(fileRow(page, "image.bin")).toBeVisible();
  await expect(saveStatus(page)).toHaveText(/Enregistré · révision [56]/);
  await expect.poll(() => published(page, id, "donnees.csv")).toBe("a;b\n1;2\n");
  await expect
    .poll(async () => {
      const session = await (await page.request.get(`${base()}/api/workspaces/${id}/session?holder=e2e-check`)).json();
      const entry = session.manifest["image.bin"];
      return entry ? [...(await (await page.request.get(`${base()}/api/workspaces/${id}/blobs/${entry.sha256}`)).body())] : null;
    })
    .toEqual([...binary]);

  expect(errors).toEqual([]);
});

test("stop drops what the interrupted script wrote (AGT-03)", async ({ page }) => {
  await signIn(page);
  const id = await createWorkspace(page, `Arrêt ${Date.now()}`);
  await expect(saveStatus(page)).toHaveText(/Enregistré · révision 1/);

  await send(page, "shell: echo pendant > pendant.md; while true; do :; done");
  const stop = page.getByRole("button", { name: "Stop" });
  await expect(conversation(page).locator(".tool-status")).toHaveText("en cours…");
  await stop.click();

  await expect(page.getByText("Le script en cours a été interrompu")).toBeVisible();
  await expect(conversation(page).locator(".tool-status")).toHaveText("interrompu");
  await expect(stop).toBeDisabled();
  await expect(fileRow(page, "pendant.md")).toHaveCount(0);
  await expect(saveStatus(page)).toHaveText(/Enregistré · révision 1/);
  expect(await published(page, id, "pendant.md")).toBeNull();

  // The shell still works, and the next turn too.
  await send(page, "écris apres.md: suite");
  await expect(fileRow(page, "apres.md")).toBeVisible();
  await expect(saveStatus(page)).toHaveText(/Enregistré · révision 2/);
});

test("a second tab reads only until it takes the writing over", async ({ browser }) => {
  const context = await browser.newContext();
  const first = await context.newPage();
  await signIn(first);
  const id = await createWorkspace(first, `Onglets ${Date.now()}`);
  await expect(saveStatus(first)).toHaveText(/Enregistré · révision 1/);

  const second = await context.newPage();
  await second.goto(`${base()}/w/${id}`);
  await expect(saveStatus(second)).toHaveText(/Lecture seule/);
  await expect(second.getByRole("textbox", { name: "Message" })).toHaveAttribute("readonly", "");

  await second.getByRole("button", { name: "Reprendre l'écriture ici" }).click();
  await expect(saveStatus(second)).toHaveText(/Enregistré · révision 1/);

  // A late write of the first tab is refused, and it goes read only.
  const command = first.getByRole("textbox", { name: /Commande/ });
  await command.fill("echo tard > tard.txt");
  await command.press("Enter");
  await expect(saveStatus(first)).toHaveText(/Lecture seule/);
  expect(await published(first, id, "tard.txt")).toBeNull();

  await context.close();
});

test("the workspace page asks for nothing that is missing, apart from the favicon of the server", async ({ page }) => {
  // Chromium asks for /favicon.ico on its own: the server pages declare no
  // icon and the server has none. That request does not show as a response
  // of the page, only as a console error, hence both listeners.
  const failed: string[] = [];
  page.on("response", (response) => {
    if (response.status() >= 400) failed.push(`${response.status()} ${response.url()}`);
  });
  page.on("console", (message) => {
    if (message.type() === "error" && /status of 4\d\d/.test(message.text())) failed.push(`console ${message.location().url}`);
  });

  await signIn(page);
  await createWorkspace(page, `Ressources ${Date.now()}`);
  await send(page, "écris notes.md: bonjour");
  await expect(fileRow(page, "notes.md")).toBeVisible();
  await expect(saveStatus(page)).toHaveText(/Enregistré · révision 2/);
  await page.reload();
  await expect(fileRow(page, "notes.md")).toBeVisible();

  expect(failed.filter((entry) => !entry.endsWith("/favicon.ico"))).toEqual([]);
});
