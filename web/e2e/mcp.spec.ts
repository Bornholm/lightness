// The tools of a remote MCP server, in the terminal and for the agent. The
// development server declares a fake MCP server as "crm" and approves its
// tools: search and image are read, push is not classified.

import { expect, test } from "@playwright/test";
import { base, conversation, createWorkspace, fileRow, publishedBytes, saveStatus, send, signIn, signInNextAs } from "./helpers";

test("an MCP tool classified read is a command of the terminal (M-07)", async ({ page }) => {
  const errors: string[] = [];
  page.on("pageerror", (err) => errors.push(err.message));

  await signIn(page);
  const id = await createWorkspace(page, { name: `MCP ${Date.now()}` });

  const command = page.getByRole("textbox", { name: /Commande/ });
  const output = page.getByRole("log", { name: "Sortie du terminal" });

  await command.fill("crm search --query facture | grep title");
  await command.press("Enter");
  await expect(output).toContainText('"title": "Facture 2026-002"');
  await expect(output).toContainText('"title": "Facture 2026-001"');
  await expect(output).not.toContainText("doc-1");

  // The help comes from the schema of the tool.
  await command.fill("crm search --help");
  await command.press("Enter");
  await expect(output).toContainText("--query <string>");

  // A tool that is not read stays a tool of the agent.
  await command.fill("crm push --id 7");
  await command.press("Enter");
  await expect(output).toContainText("crm push: this tool is not allowed in the shell");

  // Binary content goes to the standard output, for a redirection.
  await command.fill("crm image > logo.png");
  await command.press("Enter");
  await expect(fileRow(page, "logo.png")).toBeVisible();
  await expect(saveStatus(page)).toHaveText(/Enregistré · révision 2/);
  await expect.poll(async () => (await publishedBytes(page, id, "logo.png"))?.subarray(0, 4).toString("latin1")).toBe("\x89PNG");

  expect(errors).toEqual([]);
});

test("the agent uses the MCP tools, in the shell and as tools", async ({ page }) => {
  await signIn(page);
  await createWorkspace(page, { name: `MCP agent ${Date.now()}` });

  // In a script of the agent, piped like any command.
  await send(page, "shell: crm search --query durand | grep title");
  await expect(conversation(page)).toContainText("Contrat de maintenance");

  // As a tool of the agent: read, so no confirmation.
  await send(page, "cherche dans le crm");
  await expect(conversation(page).getByText("crm_search", { exact: true })).toBeVisible();
  await expect(conversation(page)).toContainText("Facture 2026-001");

  // Not classified: the user is asked, and the card names the server.
  await send(page, "envoie au crm");
  const card = conversation(page).locator('section[data-confirm="crm_push"]');
  await expect(card).toContainText("du serveur MCP « CRM de démonstration »");
  await expect(card).toContainText("http://127.0.0.1");
  await card.getByRole("button", { name: "Refuser" }).click();
  await expect(conversation(page).locator(".tool-status").last()).toHaveText(/refus/);
});

test("the administration lists the MCP servers and their tools", async ({ browser }) => {
  const context = await browser.newContext();
  const admin = await context.newPage();
  try {
    await signInNextAs(admin, "root@exemple.fr");
    await signIn(admin);
    await admin.goto(base() + "/admin/mcp");
    await expect(admin.getByRole("heading", { name: "CRM de démonstration" })).toBeVisible();
    const crm = admin.locator(`section[data-mcp-server="crm"]`);
    const tools = crm.getByRole("table");
    await expect(tools).toContainText("crm.search");
    await expect(tools).toContainText("Approuvé");
    await expect(tools).toContainText("non classé : confirmation à chaque appel");
    await expect(crm.getByText("Données d'identité transmises : aucune.")).toBeVisible();
    await expect(crm.getByRole("button", { name: "Actualiser" })).toBeVisible();
  } finally {
    await signInNextAs(admin);
    await context.close();
  }
});
