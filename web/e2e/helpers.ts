// What the acceptance, narrow view and accessibility tests share: signing
// in, creating a workspace, reading what the server recorded, and switching
// the account the fake identity provider signs in.

import { expect, type Browser, type BrowserContext, type Page } from "@playwright/test";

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

/** Fills the creation form of the home page and returns the new workspace. */
export async function createWorkspace(page: Page, creation: Creation): Promise<string> {
  await page.getByLabel("Nom", { exact: true }).fill(creation.name);
  if (creation.template) await page.getByLabel("Modèle de workspace").selectOption({ label: creation.template });
  await page.getByLabel("Modèle LLM").selectOption({ label: creation.model ?? DEMO_MODEL });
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

/** The bytes of a file in the published revision, or null. */
export async function publishedBytes(page: Page, id: string, path: string): Promise<Buffer | null> {
  const entry = (await session(page, id)).manifest[path];
  if (!entry) return null;
  const blob = await page.request.get(`${base()}/api/workspaces/${id}/blobs/${entry.sha256}`);
  expect(blob.ok()).toBeTruthy();
  return await blob.body();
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
