import { expect, test, type Page } from "@playwright/test";
import { createWorkspace, saveStatus, send, session, signIn } from "./helpers";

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
  await expect(list.getByRole("option")).toHaveText([/\/help/, /\/compact/, /\/reset/, /\/remember/]);
  await box.fill("/res");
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
  await expect(page.getByRole("status").filter({ hasText: "Les commandes de la conversation" }).getByRole("term")).toHaveText([/\/help/, /\/compact/, /\/reset/, /\/remember/]);
  await send(page, "/inconnue");
  await expect(page.getByRole("alert")).toContainText("Commande inconnue : /inconnue");
  await send(page, "//reset tel quel");
  await expect(log.getByLabel("Votre message").last().locator("p").first()).toHaveText("/reset tel quel");
  await turnDone(page, id);

  // The marks stay where they were after a reload.
  await page.reload();
  await expect(page.getByRole("log", { name: "Conversation" }).getByRole("note")).toHaveCount(2);
  const state = await session(page, id);
  expect(state.marks.map((m: { kind: string }) => m.kind)).toEqual(["compact", "reset"]);
});

test("a command of the workspace: a file commands/<name>.md becomes a message", async ({ page }) => {
  await signIn(page);
  const id = await createWorkspace(page, { name: `Commande du workspace ${Date.now()}` });

  // Written from the terminal: the composer offers it once saved.
  const terminal = page.getByRole("textbox", { name: /Commande/ });
  await terminal.fill("mkdir -p commands && printf '%s\\n' '---' 'description: Résume un fichier' 'argument-hint: <fichier>' '---' 'Résume $ARGUMENTS en trois lignes.' > commands/resume.md");
  await terminal.press("Enter");
  await expect(saveStatus(page)).toHaveText(/Enregistré · révision 2/);

  const box = page.getByRole("textbox", { name: "Message" });
  await box.fill("/resu");
  await expect(page.getByRole("listbox", { name: "Commandes" }).getByRole("option")).toHaveText([/\/resume <fichier>\s*Résume un fichier/]);
  await box.press("Tab");
  await box.pressSequentially("notes.md");
  await box.press("Enter");

  const log = page.getByRole("log", { name: "Conversation" });
  const mine = log.getByLabel("Votre message").last();
  await expect(mine.locator(".msg-command")).toHaveText("/resume notes.md");
  await mine.getByText("Texte envoyé à l'agent").click();
  await expect(mine).toContainText("Résume notes.md en trois lignes.");
  await expect(log).toContainText("Vous avez dit : Résume notes.md en trois lignes.");
  await expect.poll(async () => (await session(page, id)).turn?.status ?? "done").toBe("done");
});

test("a command of an extension: /remember of the memory", async ({ page }) => {
  await signIn(page);
  const id = await createWorkspace(page, { name: `Commande d'extension ${Date.now()}` });
  const box = page.getByRole("textbox", { name: "Message" });

  await box.fill("/rem");
  await expect(page.getByRole("listbox", { name: "Commandes" }).getByRole("option")).toHaveText([/\/remember <ce qu'il faut retenir>\s*Fait retenir/]);

  // Without a fact, the extension says what to type.
  await send(page, "/remember");
  await expect(page.getByRole("status").filter({ hasText: "Écrivez ce que l'agent doit retenir" })).toBeVisible();

  // With one, its text goes to the agent as the user's message.
  await send(page, "/remember les montants sont HT");
  const log = page.getByRole("log", { name: "Conversation" });
  await expect(log.getByLabel("Votre message").last().locator("p").first()).toHaveText("Remember this, as a memory of this workspace, following your rules on memory: les montants sont HT");
  await expect(log).toContainText("Vous avez dit : Remember this");
  // What the extension said stays beside the turn it sent.
  await expect(page.getByRole("status").filter({ hasText: "il enregistre ce souvenir" })).toBeVisible();
  await expect.poll(async () => (await session(page, id)).turn?.status ?? "done").toBe("done");
});
