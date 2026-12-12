// The narrow view, 390 px wide like a phone: conversation, files and
// terminal are separate views, reached with the keyboard, and nothing makes
// the page scroll sideways, an extension frame and a produced file card
// included.

import { expect, test, type Page } from "@playwright/test";
import { block, conversation, createWorkspace, fileRow, send, session, signIn } from "./helpers";

test.use({ viewport: { width: 390, height: 844 } });

/**
 * What sticks out of the viewport, sideways. What a box that scrolls on its
 * own holds (a code block, a wide table) is left out: the page does not
 * scroll for it.
 */
async function overflow(page: Page): Promise<string[]> {
  const found: string[] = [];
  // Inside the frames of the extensions.
  for (const frame of page.frames()) {
    if (frame === page.mainFrame()) continue;
    const [scroll, client] = await frame.evaluate(() => [document.documentElement.scrollWidth, document.documentElement.clientWidth]);
    if (scroll > client) found.push(`frame ${frame.url()}: ${scroll} > ${client}`);
  }
  return found.concat(await page.evaluate(() => {
    const width = document.documentElement.clientWidth;
    const found: string[] = [];
    if (document.documentElement.scrollWidth > width) found.push(`document: ${document.documentElement.scrollWidth} > ${width}`);
    const scrolls = (el: Element) => /(auto|scroll)/.test(getComputedStyle(el).overflowX);
    for (const el of document.body.querySelectorAll("*")) {
      const rect = el.getBoundingClientRect();
      if (rect.width === 0 || rect.height === 0 || rect.right <= width + 1) continue;
      let parent = el.parentElement;
      let inside = false;
      while (parent && parent !== document.body) {
        if (scrolls(parent)) inside = true;
        parent = parent.parentElement;
      }
      if (!inside && getComputedStyle(el).visibility !== "hidden") {
        found.push(`${el.tagName.toLowerCase()}${el.id ? "#" + el.id : ""}.${[...el.classList].join(".")}: right ${Math.round(rect.right)}`);
      }
    }
    return found;
  }));
}

test("narrow view: separate views, keyboard, no sideways scrolling", async ({ page }) => {
  await signIn(page);
  expect(await overflow(page)).toEqual([]);
  const id = await createWorkspace(page, { name: `Étroit ${Date.now()}` });

  const tabs = page.getByRole("tablist", { name: "Vues du workspace" });
  await expect(tabs).toBeVisible();
  const chatTab = page.getByRole("tab", { name: "Conversation" });
  const filesTab = page.getByRole("tab", { name: "Fichiers" });
  const terminalTab = page.getByRole("tab", { name: "Terminal" });
  await expect(chatTab).toHaveAttribute("aria-selected", "true");
  await expect(page.getByRole("textbox", { name: "Message" })).toBeVisible();
  await expect(page.getByRole("heading", { name: "Fichiers" })).toBeHidden();
  expect(await overflow(page)).toEqual([]);

  // The tabs with the keyboard: Tab reaches the selected one, the arrows
  // move between them.
  await page.keyboard.press("Tab");
  for (let i = 0; i < 30 && !(await chatTab.evaluate((el) => el === document.activeElement)); i++) await page.keyboard.press("Tab");
  await expect(chatTab).toBeFocused();
  await page.keyboard.press("ArrowRight");
  await expect(filesTab).toBeFocused();
  await expect(filesTab).toHaveAttribute("aria-selected", "true");
  await expect(page.getByRole("heading", { name: "Fichiers" })).toBeVisible();
  await expect(page.getByRole("textbox", { name: "Message" })).toBeHidden();
  expect(await overflow(page)).toEqual([]);

  await page.keyboard.press("ArrowRight");
  await expect(terminalTab).toBeFocused();
  const command = page.getByRole("textbox", { name: /Commande/ });
  await expect(command).toBeVisible();
  await page.keyboard.press("Tab");
  for (let i = 0; i < 10 && !(await command.evaluate((el) => el === document.activeElement)); i++) await page.keyboard.press("Tab");
  await expect(command).toBeFocused();
  await page.keyboard.type("echo étroit > etroit.txt");
  await page.keyboard.press("Enter");
  await expect(page.getByRole("log", { name: "Sortie du terminal" })).toContainText("echo étroit");
  expect(await overflow(page)).toEqual([]);

  await terminalTab.focus();
  await page.keyboard.press("ArrowLeft");
  await expect(filesTab).toBeFocused();
  await expect(fileRow(page, "etroit.txt")).toBeVisible();
  await page.keyboard.press("Home");
  await expect(chatTab).toBeFocused();
  await expect(page.getByRole("textbox", { name: "Message" })).toBeVisible();

  // An extension question in the thread, answered with the keyboard.
  await send(page, "un qcm");
  const question = block(page, "ask");
  await expect(question).toContainText("En attente de votre réponse");
  const qcm = page.frameLocator('iframe[title="QCM : ask"]');
  await expect(qcm.getByRole("radio", { name: "Markdown" })).toBeVisible();
  expect(await overflow(page)).toEqual([]);
  await qcm.getByRole("radio", { name: "PDF" }).focus();
  await page.keyboard.press("ArrowDown");
  await expect(qcm.getByRole("radio", { name: "Markdown" })).toBeChecked();
  await page.keyboard.press("Tab");
  await expect(qcm.getByRole("button", { name: "Répondre" })).toBeFocused();
  await page.keyboard.press("Enter");
  await expect(question).toContainText("Répondu");
  await expect.poll(async () => (await session(page, id)).turn.status).toBe("done");

  // A file produced by a server tool, offered in the thread.
  const tools = (await session(page, id)).tools ?? [];
  const tool = tools.find((t: any) => t.spec?.name === "documents_render_pdf");
  expect(tool, "the PDF plugin is not in the catalog: run make plugins").toBeTruthy();
  await send(page, "pdf");
  if (tool.confirm) await conversation(page).getByRole("button", { name: "Autoriser" }).click();
  const offered = conversation(page).locator("section[data-offered]").last();
  const save = offered.getByRole("button", { name: "Enregistrer dans le workspace" });
  await expect(save).toBeVisible();
  expect(await overflow(page)).toEqual([]);
  await save.focus();
  await page.keyboard.press("Enter");
  await expect(offered.getByRole("status")).toContainText("Enregistré dans");
  expect(await overflow(page)).toEqual([]);
});
