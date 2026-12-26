// The workspace page in a real browser, against the development server: a
// fake identity provider signs alice@exemple.fr in, and a fake model answers
// "écris <fichier>: <texte>" with a write_file call.

import { expect, test, type Page, type Locator } from "@playwright/test";
import { DEMO_MODEL, SPARE_MODEL, openTerminal, pickModel, openCreation } from "./helpers";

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
  await openCreation(page);
  await page.getByLabel("Nom", { exact: true }).fill(name);
  await pickModel(page, page.getByRole("combobox", { name: "Modèle LLM" }), DEMO_MODEL);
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
  await openTerminal(page);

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

  // The user changes the file by hand: Markdown opens on its preview.
  await fileRow(page, "notes.md").click();
  const notes = page.getByRole("region", { name: "Édition de notes.md" });
  await expect(notes.locator(".editor-preview")).toHaveText("bonjour");
  await notes.getByRole("button", { name: "Source" }).click();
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
  // Between two turns, Send takes back the place of Stop.
  await expect(page.getByRole("button", { name: "Arrêter le tour" })).toHaveCount(0);
  await expect(page.getByRole("button", { name: "Envoyer", exact: true })).toBeVisible();
  await expect(saveStatus(page)).toHaveText(/Enregistré · révision 3/);
  expect(await published(page, id, "notes.md")).toBe("version humaine\n");
  await page.getByRole("button", { name: "Fermer notes.md" }).click();
  await fileRow(page, "notes.md").click();
  await expect(page.locator(".editor-preview")).toHaveText("version humaine");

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
  // Stop takes the place of Send while the turn runs.
  const stop = page.getByRole("button", { name: "Arrêter le tour" });
  await expect(conversation(page).locator(".tool-status")).toHaveText("en cours…");
  await expect(page.getByRole("button", { name: "Envoyer", exact: true })).toHaveCount(0);
  await stop.click();

  await expect(page.getByText("Le script en cours a été interrompu")).toBeVisible();
  await expect(conversation(page).locator(".tool-status")).toHaveText("interrompu");
  await expect(stop).toHaveCount(0);
  await expect(page.getByRole("button", { name: "Envoyer", exact: true })).toBeVisible();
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
  await openTerminal(first);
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

test("the conversation takes the room, and the terminal waits folded under the files", async ({ page }) => {
  await signIn(page);
  await createWorkspace(page, `Disposition ${Date.now()}`);

  const fold = page.getByRole("button", { name: "Terminal", exact: true }).and(page.locator("[aria-expanded]"));
  const command = page.getByRole("textbox", { name: /Commande/ });
  const box = async (selector: string) => (await page.locator(selector).boundingBox())!;

  // Folded, the terminal is one line under the files, and the conversation
  // has the rest of the width.
  await expect(fold).toHaveAttribute("aria-expanded", "false");
  await expect(command).toBeHidden();
  const side = await box(".ws-side");
  const chat = await box(".ws-chat");
  expect(chat.width).toBeGreaterThan(side.width * 2);
  expect((await box(".ws-side-terminal")).height).toBeLessThan(48);

  // Unfolded, it runs in the same column, under the files.
  await fold.click();
  await expect(command).toBeVisible();
  const files = await box(".ws-side-files");
  const terminal = await box(".ws-side-terminal");
  expect(terminal.x).toBe(side.x);
  // The column has a border on its right.
  expect(Math.abs(terminal.width - side.width)).toBeLessThanOrEqual(1);
  expect(terminal.y).toBeGreaterThanOrEqual(files.y + files.height - 1);
  expect((await box(".ws-chat")).width).toBe(chat.width);
  await command.fill("echo ouvert-$((6*7))");
  await command.press("Enter");
  await expect(page.getByRole("log", { name: "Sortie du terminal" })).toContainText("ouvert-42");

  // The browser remembers it, one way and the other.
  await page.reload();
  await expect(fold).toHaveAttribute("aria-expanded", "true");
  await expect(command).toBeVisible();
  await fold.click();
  await expect(command).toBeHidden();
  await page.reload();
  await expect(fold).toHaveAttribute("aria-expanded", "false");

  // Without the files, the button of the activity bar shows it alone.
  const activity = page.getByRole("navigation", { name: "Vues du workspace" });
  await activity.getByRole("button", { name: "Fichiers" }).click();
  await expect(page.locator(".ws-side")).toBeHidden();
  await activity.getByRole("button", { name: "Terminal" }).click();
  await expect(command).toBeVisible();
  await expect(activity.getByRole("button", { name: "Terminal" })).toHaveAttribute("aria-pressed", "true");
});

test("the parts of the workspace are resized, and come back at their size", async ({ page }) => {
  await signIn(page);
  await createWorkspace(page, `Tailles ${Date.now()}`);
  await openTerminal(page);

  const box = async (selector: string) => (await page.locator(selector).boundingBox())!;
  const handle = (name: string) => page.getByRole("separator", { name });
  const drag = async (name: string, dx: number, dy: number) => {
    const at = (await handle(name).boundingBox())!;
    const x = at.x + at.width / 2;
    const y = at.y + at.height / 2;
    await page.mouse.move(x, y);
    await page.mouse.down();
    await page.mouse.move(x + dx / 2, y + dy / 2);
    await page.mouse.move(x + dx, y + dy);
    await page.mouse.up();
  };

  // The side column, dragged by its right edge.
  const side = await box(".ws-side");
  await drag("Largeur de la colonne des fichiers", 120, 0);
  expect((await box(".ws-side")).width).toBeCloseTo(side.width + 120, 0);

  // The terminal, dragged by its top edge, then moved with the keyboard.
  const terminal = await box(".ws-side-terminal");
  await drag("Hauteur du terminal", 0, 80);
  expect((await box(".ws-side-terminal")).height).toBeCloseTo(terminal.height - 80, 0);
  await handle("Hauteur du terminal").focus();
  await page.keyboard.press("ArrowUp");
  expect((await box(".ws-side-terminal")).height).toBeCloseTo(terminal.height - 64, 0);
  await expect(handle("Hauteur du terminal")).toHaveAttribute("aria-valuenow", String(Math.round(terminal.height - 64)));

  // Beside an open file, the conversation has a handle of its own.
  await expect(handle("Largeur de la conversation")).toHaveCount(0);
  const command = page.getByRole("textbox", { name: /Commande/ });
  await command.fill("echo bonjour > notes.md");
  await command.press("Enter");
  await page.getByRole("button", { name: "Ouvrir notes.md" }).click();
  const chat = await box(".ws-chat");
  await drag("Largeur de la conversation", -60, 0);
  expect((await box(".ws-chat")).width).toBeCloseTo(chat.width - 60, 0);

  // A handle stops where its neighbour would have no room left.
  await drag("Largeur de la conversation", -2000, 0);
  expect((await box(".ws-chat")).width).toBeCloseTo(320, 0);
  await drag("Largeur de la conversation", 100, 0);

  // After a reload the parts are where they were left.
  const before = { side: await box(".ws-side"), terminal: await box(".ws-side-terminal") };
  await page.reload();
  await expect(command).toBeVisible();
  expect((await box(".ws-side")).width).toBe(before.side.width);
  expect((await box(".ws-side-terminal")).height).toBe(before.terminal.height);
  await page.getByRole("button", { name: "Ouvrir notes.md" }).click();
  await expect(handle("Largeur de la conversation")).toBeVisible();
  expect((await box(".ws-chat")).width).toBeCloseTo(420, 0);

  // A double click gives a size back to the page.
  await handle("Largeur de la colonne des fichiers").dblclick();
  expect((await box(".ws-side")).width).toBe(side.width);
});

test("the model picker filters the models as one types, and the keyboard picks one", async ({ page }) => {
  await signIn(page);
  await createWorkspace(page, `Filtre ${Date.now()}`);
  const picker = page.getByRole("combobox", { name: "Modèle", exact: true });
  await expect(picker).toHaveValue(DEMO_MODEL);

  // Typing filters, without accents; Enter picks and sends nothing.
  await picker.click();
  await expect(picker).toHaveAttribute("aria-expanded", "true");
  await expect(picker).toHaveValue("");
  await picker.fill("modele appoint");
  await expect(page.getByRole("option")).toHaveText([SPARE_MODEL]);
  await picker.press("Enter");
  await expect(picker).toHaveValue(SPARE_MODEL);
  await expect(picker).toHaveAttribute("aria-expanded", "false");
  await expect(conversation(page).getByText("Vous avez dit")).toHaveCount(0);

  // Escape leaves the model as it was, and nothing matching says so.
  await picker.click();
  await picker.fill("introuvable");
  await expect(page.getByRole("status").filter({ hasText: "Aucun modèle ne correspond à « introuvable »." })).toBeVisible();
  await picker.press("Escape");
  await expect(picker).toHaveValue(SPARE_MODEL);

  // Typed after Escape, a letter starts a new filter; Backspace empties the
  // field and lists every model; a paste replaces the name too.
  await picker.pressSequentially("app");
  await expect(picker).toHaveValue("app");
  await expect(page.getByRole("option")).toHaveText([SPARE_MODEL]);
  await picker.press("Escape");
  await expect(picker).toHaveValue(SPARE_MODEL);
  await picker.press("Backspace");
  await expect(picker).toHaveValue("");
  await expect(page.getByRole("option")).toHaveCount(2);
  await picker.press("Escape");
  await page.context().grantPermissions(["clipboard-read", "clipboard-write"]);
  await page.evaluate(() => navigator.clipboard.writeText("appoint"));
  await picker.press("ControlOrMeta+V");
  await expect(picker).toHaveValue("appoint");
  await expect(page.getByRole("option")).toHaveText([SPARE_MODEL]);
  await picker.press("Escape");
  await expect(picker).toHaveValue(SPARE_MODEL);
  await startsOver(picker);
  await expect(picker).toHaveValue(SPARE_MODEL);

  // The arrows move in the list; the choice is the workspace's.
  await picker.press("ArrowDown");
  await picker.fill("demonstration");
  await picker.press("ArrowDown");
  await expect(page.getByRole("option", { selected: true })).toHaveCount(1);
  const chosen = (await page.getByRole("option", { selected: true }).textContent())!;
  await picker.press("Enter");
  await expect(picker).toHaveValue(chosen);
  await page.reload();
  await expect(picker).toHaveValue(chosen);
});

/**
 * Once an arrow moved the cursor inside the name a closed model field shows,
 * all of it still goes: with a letter, a word erased, a paste ("appoint" is on
 * the clipboard), a text that comes without a key, and a composition, which a
 * phone's keyboard makes and the page cannot stop.
 */
async function startsOver(field: Locator) {
  const cdp = await field.page().context().newCDPSession(field.page());
  const edits: [string, () => Promise<unknown>][] = [
    ["app", () => field.pressSequentially("app")],
    ["", () => field.press("Backspace")],
    ["", () => field.press("ControlOrMeta+Backspace")],
    ["appoint", () => field.press("ControlOrMeta+V")],
    ["appoint", () => field.page().keyboard.insertText("appoint")],
    ["app", () => cdp.send("Input.imeSetComposition", { text: "app", selectionStart: 3, selectionEnd: 3 })],
  ];
  for (const [expected, edit] of edits) {
    await field.press("ArrowLeft");
    await edit();
    await expect(field).toHaveAttribute("aria-expanded", "true");
    await expect(field).toHaveValue(expected);
    await field.press("Escape");
  }

  // Two letters in a row, before the page draws again: the second is left to
  // the browser, which adds it to the first.
  const second = await field.evaluate((el) => {
    const type = (data: string) => el.dispatchEvent(new InputEvent("beforeinput", { inputType: "insertText", data, bubbles: true, cancelable: true }));
    type("a");
    return { left: type("p"), value: (el as HTMLInputElement).value };
  });
  expect(second).toEqual({ left: true, value: "a" });
  await expect(field).toHaveAttribute("aria-expanded", "true");
  await field.press("Escape");
}

test("the model field of the creation form starts a new filter when one types after Escape", async ({ page }) => {
  await signIn(page);
  await openCreation(page);
  const field = page.getByRole("combobox", { name: "Modèle LLM" });
  await field.click();
  await field.fill("appoint");
  await field.press("Escape");
  await expect(field).toHaveValue("Choisir plus tard");
  await page.context().grantPermissions(["clipboard-read", "clipboard-write"]);
  await page.evaluate(() => navigator.clipboard.writeText("appoint"));
  await startsOver(field);
  await expect(field).toHaveValue("Choisir plus tard");
  await field.pressSequentially("appoint");
  await expect(field).toHaveValue("appoint");
  const list = page.locator(`#${await field.getAttribute("aria-controls")}`);
  await expect(list.getByRole("option")).toHaveText([SPARE_MODEL]);
  await field.press("Enter");
  await expect(field).toHaveValue(SPARE_MODEL);
  await expect(page.locator('select[name="model_id"] option:checked')).toHaveText(SPARE_MODEL);
});
