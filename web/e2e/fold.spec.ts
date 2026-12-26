import { expect, test, type Page } from "@playwright/test";
import { createWorkspace, send, session, signIn } from "./helpers";

async function turnDone(page: Page, id: string) {
  await expect.poll(async () => (await session(page, id)).turn?.status ?? "done").toBe("done");
}

// An open tool block takes the room of its content: the blocks after it
// move down instead of being covered.
test("an open tool block pushes what follows", async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 600 });
  await signIn(page);
  const id = await createWorkspace(page, { name: `Plier ${Date.now()}` });
  const log = page.getByRole("log", { name: "Conversation" });

  for (let i = 0; i < 4; i++) {
    await send(page, "shell: seq 1 200");
    await turnDone(page, id);
  }

  const tools = log.locator("details.tool");
  await expect(tools).toHaveCount(4);
  // A closed block holds nothing that could be painted over the others.
  await expect(tools.locator(".tool-pre")).toHaveCount(0);
  await tools.nth(1).locator("summary").click();
  await expect(tools.nth(1).locator(".tool-pre").first()).toBeVisible();

  const open = await tools.nth(1).boundingBox();
  const pre = await tools.nth(1).locator(".tool-pre").first().boundingBox();
  const next = await tools.nth(2).boundingBox();
  expect(open && pre && next).toBeTruthy();
  // The block holds its content, and the next one starts below it.
  expect(open!.y + open!.height).toBeGreaterThanOrEqual(pre!.y + pre!.height);
  expect(next!.y).toBeGreaterThanOrEqual(open!.y + open!.height);
});

// Calls made in a row share one list; past three, the older ones fold into
// one line, whose button keeps the focus and folds them again.
test("calls in a row make one list, whose older calls fold", async ({ page }) => {
  await signIn(page);
  const id = await createWorkspace(page, { name: `Grouper ${Date.now()}` });
  const log = page.getByRole("log", { name: "Conversation" });

  await send(page, "enchaîne: echo un ; echo deux ; cat absent.md ; echo quatre ; echo cinq");
  await turnDone(page, id);

  const group = log.getByRole("group", { name: "5 appels d'outils" });
  await expect(group.locator("details.tool")).toHaveCount(2);
  await expect(group.locator(".tool-hint")).toHaveText(["echo quatre", "echo cinq"]);
  const fold = group.getByRole("button", { name: /3 appels précédents, dont 1 sans succès/ });
  await expect(fold).toHaveAttribute("aria-expanded", "false");

  await fold.focus();
  await page.keyboard.press("Enter");
  await expect(group.locator("details.tool")).toHaveCount(5);
  await expect(group.locator(".tool-error .tool-hint")).toHaveText("cat absent.md");
  await expect(fold).toBeFocused();
  await expect(fold).toHaveAttribute("aria-expanded", "true");

  await page.keyboard.press("Enter");
  await expect(group.locator("details.tool")).toHaveCount(2);
});

// The field of a message grows with its text, up to seven lines, and again
// when the same text wraps on more lines in a narrower field.
test("the field of a message grows with its text and with a narrower width", async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 800 });
  await signIn(page);
  await createWorkspace(page, { name: `Grandir ${Date.now()}` });
  const field = page.getByRole("textbox", { name: "Message" });
  const height = async () => (await field.boundingBox())!.height;

  const empty = await height();
  await field.fill("Une phrase assez longue pour tenir sur une ligne en bureau mais sur plusieurs dans un téléphone, sans retour à la ligne.");
  const wide = await height();
  await page.setViewportSize({ width: 360, height: 800 });
  await expect.poll(height).toBeGreaterThan(wide);

  await field.fill(Array.from({ length: 20 }, (_, i) => `ligne ${i}`).join("\n"));
  // Seven lines of 24 px and the padding of the field.
  await expect.poll(height).toBeLessThanOrEqual(7 * 24 + 20);
  expect(await field.evaluate((el) => getComputedStyle(el).overflowY)).toBe("auto");
  expect(empty).toBeLessThan(wide + 1);
});
