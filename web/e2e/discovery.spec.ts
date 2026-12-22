// Models a provider discovers for each user. The development server declares
// "Passerelle personnelle", a provider in user-token mode that lists its own
// models, for nora@exemple.fr and omar@exemple.fr only.

import { expect, test, type Page } from "@playwright/test";
import { base, conversation, createWorkspace, pickModel, send, signIn, signInNextAs } from "./helpers";

const LINK_ENTRY = "Relier mon compte pour voir les modèles · Passerelle personnelle (compte à relier)";
const DISCOVERED = "Modèle découvert · Passerelle personnelle (mon compte)";

/** Drops the account the user linked to the gateway, if any. */
async function unlink(page: Page) {
  const csrf = await page.locator("#app").getAttribute("data-csrf");
  const { models } = await (await page.request.get(`${base()}/api/models`)).json();
  const entry = models.find((m: { provider_name: string }) => m.provider_name === "Passerelle personnelle");
  if (!entry) return;
  const response = await page.request.post(`${base()}/api/llm/${entry.provider_id}/unlink`, { headers: { "X-CSRF-Token": csrf ?? "" } });
  expect(response.ok()).toBeTruthy();
}

test("a user links their account to a provider, then picks one of the models it lists for them", async ({ page }) => {
  const errors: string[] = [];
  page.on("pageerror", (err) => errors.push(err.message));

  await signInNextAs(page, "nora@exemple.fr");
  try {
    await signIn(page);
    await createWorkspace(page, { name: `Découverte ${Date.now()}` });
    await unlink(page);
    await page.reload();

    // Before the linking the provider shows one entry, which leads to it.
    const picker = page.getByRole("combobox", { name: "Modèle", exact: true });
    await picker.click();
    await picker.fill("passerelle personnelle");
    await expect(page.getByRole("option")).toHaveText([LINK_ENTRY]);
    await page.getByRole("option", { name: LINK_ENTRY }).click();
    await send(page, "bonjour");
    await page.getByRole("link", { name: "Relier mon compte" }).click();

    // Back in the workspace, the provider lists the models of the account.
    await page.waitForURL(/\/w\/[0-9a-f-]+/);
    await picker.click();
    await picker.fill("passerelle personnelle");
    await expect(page.getByRole("option")).toHaveText([DISCOVERED, "equipe/rapide · Passerelle personnelle (mon compte)"]);
    await page.keyboard.press("Escape");
    await pickModel(page, picker, DISCOVERED);
    await send(page, "bonjour");
    await expect(conversation(page).getByText("Vous avez dit : bonjour")).toBeVisible();

    expect(errors).toEqual([]);
  } finally {
    await unlink(page).catch(() => undefined);
    await signInNextAs(page);
  }
});
