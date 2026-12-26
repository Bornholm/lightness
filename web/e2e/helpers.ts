// What the acceptance, narrow view and accessibility tests share: signing
// in, creating a workspace, reading what the server recorded, and switching
// the account the fake identity provider signs in.

import { expect, type Browser, type BrowserContext, type Locator, type Page } from "@playwright/test";

export const base = () => {
  const url = process.env.E2E_BASE_URL;
  if (!url) throw new Error("E2E_BASE_URL is not set: the global setup did not start the server");
  return url;
};

export const DEMO_MODEL = "Modèle de démonstration · Fournisseur de démonstration";
export const SPARE_MODEL = "Modèle d'appoint · Fournisseur de démonstration";

export async function signIn(page: Page) {
  await page.goto(base() + "/");
  await page.getByRole("link", { name: /Continuer avec/ }).click();
  await expect(page.getByRole("heading", { name: "Mes workspaces" })).toBeVisible();
}

export interface Creation {
  name: string;
  template?: string;
  model?: string;
}

/**
 * Picks an entry of a typeahead field, the model picker of the composer or
 * of the creation form: types the start of its name, then clicks it.
 */
export async function pickModel(page: Page, field: Locator, label: string) {
  await field.click();
  await field.fill(label.split(" · ")[0]!);
  await page.getByRole("option", { name: label, exact: true }).click();
  await expect(field).toHaveValue(label);
}

/** Opens the creation form of the home page. */
export async function openCreation(page: Page) {
  await page.getByRole("link", { name: "Nouveau workspace" }).click();
  await expect(page.getByRole("dialog", { name: "Nouveau workspace" })).toBeVisible();
}

/** Fills the creation form of the home page and returns the new workspace. */
export async function createWorkspace(page: Page, creation: Creation): Promise<string> {
  await openCreation(page);
  await page.getByLabel("Nom", { exact: true }).fill(creation.name);
  if (creation.template) await page.getByLabel("Modèle de workspace").selectOption({ label: creation.template });
  await pickModel(page, page.getByRole("combobox", { name: "Modèle LLM" }), creation.model ?? DEMO_MODEL);
  await page.getByRole("button", { name: "Créer le workspace" }).click();
  await page.waitForURL(/\/w\/[0-9a-f-]+/);
  await expect(saveStatus(page)).toHaveText(/Enregistré · révision 1/);
  await openTerminal(page);
  return new URL(page.url()).pathname.split("/")[2]!;
}

/**
 * Unfolds the terminal of the wide view, folded until someone opens it. The
 * browser remembers it: a reload of the same context keeps it open.
 */
export async function openTerminal(page: Page) {
  // The page is ready once it shows its views, as a bar or as tabs. The
  // narrow view has the terminal as a tab: there is nothing to unfold.
  await expect(page.locator(".ws-activity, .ws-tabs").first()).toBeVisible();
  const button = page.locator(".ws-activity").getByRole("button", { name: "Terminal" });
  if ((await button.count()) && (await button.getAttribute("aria-pressed")) === "false") await button.click();
}

export const saveStatus = (page: Page) => page.locator("[data-save]");
export const conversation = (page: Page) => page.getByRole("log", { name: "Conversation" });
export const fileRow = (page: Page, path: string) => page.getByRole("button", { name: `Ouvrir ${path}` });
export const block = (page: Page, tool: string) => conversation(page).locator(`section[data-interaction="${tool}"]`).last();

export async function send(page: Page, text: string) {
  const box = page.getByRole("textbox", { name: "Message" });
  await box.fill(text);
  await box.press("Enter");
}

export async function session(page: Page, id: string) {
  const response = await page.request.get(`${base()}/api/workspaces/${id}/session?holder=e2e-check`);
  expect(response.ok()).toBeTruthy();
  return await response.json();
}

/**
 * The bytes of a file in the published revision, or null. A revision
 * published between the two requests takes the read digest out of the
 * workspace: the manifest is read again then.
 */
export async function publishedBytes(page: Page, id: string, path: string): Promise<Buffer | null> {
  for (let attempt = 0; ; attempt++) {
    const entry = (await session(page, id)).manifest[path];
    if (!entry) return null;
    const blob = await page.request.get(`${base()}/api/workspaces/${id}/blobs/${entry.sha256}`);
    if (blob.status() === 404 && attempt < 5) continue;
    expect(blob.ok()).toBeTruthy();
    return await blob.body();
  }
}

export async function published(page: Page, id: string, path: string): Promise<string | null> {
  return (await publishedBytes(page, id, path))?.toString("utf8") ?? null;
}

/**
 * Changes who the fake identity provider signs in next; with no address,
 * back to the default user. The browser tests run one at a time.
 */
export async function signInNextAs(page: Page, address = "") {
  const url = process.env.E2E_CONTROL_URL;
  if (!url) throw new Error("E2E_CONTROL_URL is not set: the global setup did not start the server");
  const response = await page.request.post(`${url}/sign-in-as`, { data: address, headers: { "Content-Type": "text/plain" } });
  expect(response.status()).toBe(204);
}

/** A new browser context, like another device: its own cookies and storage. */
export async function device(browser: Browser, options: Parameters<Browser["newContext"]>[0] = {}): Promise<{ context: BrowserContext; page: Page }> {
  const context = await browser.newContext(options);
  return { context, page: await context.newPage() };
}

/** A PDF of two pages with one line of text each, with a valid xref table. */
export function pdf(lines: string[]): Buffer {
  const objects: string[] = [];
  const kids = lines.map((_, i) => `${4 + i * 2} 0 R`).join(" ");
  objects.push("<< /Type /Catalog /Pages 2 0 R >>");
  objects.push(`<< /Type /Pages /Kids [${kids}] /Count ${lines.length} >>`);
  objects.push("<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>");
  for (const [i, line] of lines.entries()) {
    const stream = `BT /F1 24 Tf 72 700 Td (${line}) Tj ET`;
    objects.push(`<< /Type /Page /Parent 2 0 R /MediaBox [0 0 595 842] /Resources << /Font << /F1 3 0 R >> >> /Contents ${5 + i * 2} 0 R >>`);
    objects.push(`<< /Length ${stream.length} >>\nstream\n${stream}\nendstream`);
  }
  let out = "%PDF-1.4\n";
  const offsets: number[] = [];
  for (const [i, object] of objects.entries()) {
    offsets.push(out.length);
    out += `${i + 1} 0 obj\n${object}\nendobj\n`;
  }
  const xref = out.length;
  out += `xref\n0 ${objects.length + 1}\n0000000000 65535 f \n`;
  for (const offset of offsets) out += `${String(offset).padStart(10, "0")} 00000 n \n`;
  out += `trailer\n<< /Size ${objects.length + 1} /Root 1 0 R >>\nstartxref\n${xref}\n%%EOF\n`;
  return Buffer.from(out, "latin1");
}
