import { expect, test, type Page } from "@playwright/test";
import { createWorkspace, send, session, signIn } from "./helpers";

async function turnDone(page: Page, id: string) {
  await expect.poll(async () => (await session(page, id)).turn?.status ?? "done").toBe("done");
}

test("the commands of the conversation: suggestions, /help, /reset, /compact", async ({ page }) => {
  await signIn(page);
  const id = await createWorkspace(page, { name: `Commandes ${Date.now()}` });
  const box = page.getByRole("textbox", { name: "Message" });
  const list = page.getByRole("listbox", { name: "Commandes" });
  const log = page.getByRole("log", { name: "Conversation" });

  // "/" suggests the commands; Tab completes the one picked.
  await box.fill("/");
  await expect(list.getByRole("option")).toHaveText([/\/help/, /\/compact/, /\/reset/]);
  await box.fill("/re");
  await expect(list.getByRole("option")).toHaveCount(1);
  await box.press("Tab");
  await expect(box).toHaveValue("/reset ");
  await expect(list).toBeHidden();

  // Nothing to forget yet: the command says so and leaves the text.
  await box.press("Enter");
  await expect(page.getByRole("alert")).toContainText("rien à oublier");
  await expect(box).toHaveValue("/reset ");

  await send(page, "bonjour");
  await turnDone(page, id);

  await send(page, "/compact");
  await expect(log.getByRole("note")).toHaveText(/\/compact : l'agent voit un résumé de ce qui précède/);
  await expect(box).toHaveValue("");

  await send(page, "encore");
  await turnDone(page, id);
  await send(page, "/reset");
  await expect(log.getByRole("note")).toHaveCount(2);
  await expect(log.getByRole("note").nth(1)).toHaveText(/\/reset : l'agent ne voit plus ce qui précède/);

  // /help lists the commands; an unknown one is refused; "//" sends the text.
  await send(page, "/help");
  await expect(page.getByRole("status").filter({ hasText: "Les commandes de la conversation" }).getByRole("term")).toHaveText([/\/help/, /\/compact/, /\/reset/]);
  await send(page, "/inconnue");
  await expect(page.getByRole("alert")).toContainText("Commande inconnue : /inconnue");
  await send(page, "//reset tel quel");
  await expect(log.getByLabel("Votre message").last()).toHaveText("/reset tel quel");
  await turnDone(page, id);

  // The marks stay where they were after a reload.
  await page.reload();
  await expect(page.getByRole("log", { name: "Conversation" }).getByRole("note")).toHaveCount(2);
  const state = await session(page, id);
  expect(state.marks.map((m: { kind: string }) => m.kind)).toEqual(["compact", "reset"]);
});
