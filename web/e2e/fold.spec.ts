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
