import { expect, test, type Page } from "@playwright/test";
import { createWorkspace, send, session, signIn } from "./helpers";

async function turnDone(page: Page, id: string) {
  await expect.poll(async () => (await session(page, id)).turn?.status ?? "done").toBe("done");
}

test("a message edited and sent again restarts the conversation from it", async ({ page }) => {
  await signIn(page);
  const id = await createWorkspace(page, { name: `Modifier ${Date.now()}` });
  const log = page.getByRole("log", { name: "Conversation" });

  await send(page, "premier message");
  await turnDone(page, id);
  await send(page, "second message");
  await turnDone(page, id);
  await expect(log).toContainText("Vous avez dit : second message");

  const first = log.getByRole("article", { name: "Votre message" }).first();
  await first.hover();
  await first.getByRole("button", { name: "Modifier ce message et le renvoyer" }).click();

  const editor = page.getByRole("form", { name: "Modifier votre message" });
  await expect(editor).toContainText("ce qui suit est retiré");
  await editor.getByRole("textbox", { name: "Nouveau texte du message" }).fill("message corrigé");
  await editor.getByRole("button", { name: "Renvoyer" }).click();

  await turnDone(page, id);
  await expect(log).toContainText("Vous avez dit : message corrigé");
  await expect(log).not.toContainText("second message");
  await expect(log).not.toContainText("premier message");

  // The server forgot the same.
  const contents = (await session(page, id)).messages.map((m: { content: string }) => m.content);
  expect(contents.join(" | ")).not.toContain("second message");
});
