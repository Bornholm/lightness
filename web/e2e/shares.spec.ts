// Public links: the owner makes one from the workspace, somebody without an
// account opens it, and it stops with a click.

import { expect, test } from "@playwright/test";
import { conversation, createWorkspace, device, fileRow, send, session, signIn } from "./helpers";

test("une conversation et un fichier se partagent par un lien public, puis se révoquent", async ({ page, browser }) => {
  await signIn(page);
  const id = await createWorkspace(page, { name: "Projet interne" });
  await send(page, "écris rapport.md: # Rapport\n\nUn mot en **gras**.\n");
  await expect.poll(async () => (await session(page, id)).turn?.status).toBe("done");
  await expect(conversation(page).locator(".msg-assistant").first()).toBeVisible();

  const dialog = page.getByRole("dialog");
  const make = async () => {
    await expect(dialog.getByLabel("Durée")).toHaveValue("7");
    await dialog.getByRole("button", { name: "Créer le lien" }).click();
    const link = await dialog.getByLabel("Lien public").inputValue();
    expect(link).toMatch(/\/s\/[\w-]{43}$/);
    return link;
  };

  await page.getByRole("button", { name: "Partager la conversation" }).click();
  await dialog.getByLabel("Titre affiché").fill("Bilan du trimestre");
  if (process.env.SHOT) await page.screenshot({ path: `${process.env.SHOT}-dialog.png` });
  const talk = await make();
  if (process.env.SHOT) await page.screenshot({ path: `${process.env.SHOT}-made.png` });
  await dialog.getByRole("button", { name: "Fermer" }).click();

  await page.getByRole("button", { name: "Fichiers", exact: true }).first().click();
  if (!(await fileRow(page, "rapport.md").isVisible())) await page.getByRole("button", { name: "Fichiers", exact: true }).first().click();
  await page.getByRole("button", { name: "Actions sur rapport.md" }).click();
  await page.getByRole("button", { name: "Partager", exact: true }).click();
  const file = await make();

  // Somebody else, without a session.
  const { context, page: visitor } = await device(browser);
  const errors: string[] = [];
  visitor.on("pageerror", (err) => errors.push(err.message));
  visitor.on("console", (message) => message.type() === "error" && errors.push(message.text()));

  await visitor.goto(talk);
  await expect(visitor.getByRole("heading", { name: "Bilan du trimestre" })).toBeVisible();
  await expect(visitor.locator(".msg-user")).toContainText("écris rapport.md");
  await expect(visitor.locator(".msg-assistant").first()).toBeVisible();
  await expect(visitor.locator("body")).not.toContainText("Projet interne");
  // The fake model quotes the result in its answer; the call itself is not here.
  await expect(visitor.locator(".tool")).toHaveCount(0);
  if (process.env.SHOT) await visitor.screenshot({ path: `${process.env.SHOT}-talk.png` });

  await visitor.goto(file);
  await expect(visitor.locator(".md strong")).toHaveText("gras");
  if (process.env.SHOT) await visitor.screenshot({ path: `${process.env.SHOT}-file.png` });
  const [download] = await Promise.all([visitor.waitForEvent("download"), visitor.getByRole("link", { name: "Télécharger le fichier" }).click()]);
  expect(download.suggestedFilename()).toBe("rapport.md");
  expect(errors).toEqual([]);

  await dialog.getByRole("link", { name: "Mes partages" }).click();
  // Other tests of the same user may have left links of their own.
  for (const link of [talk, file]) await expect(page.locator(`input[value="${link}"]`)).toHaveCount(1);
  if (process.env.SHOT) await page.screenshot({ path: `${process.env.SHOT}-list.png` });
  await page.getByRole("button", { name: "Révoquer le lien de Bilan du trimestre" }).click();
  await expect(page.getByText("Lien révoqué.")).toBeVisible();
  expect((await visitor.goto(talk))?.status()).toBe(404);
  await expect(visitor.getByRole("heading", { name: "Ce lien ne mène à rien" })).toBeVisible();
  expect((await visitor.goto(file))?.status()).toBe(200);
  await context.close();
});
