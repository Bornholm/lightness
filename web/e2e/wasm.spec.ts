// WebAssembly modules run from the files of a workspace, by the engine of
// the browser. The probe is a Go program built for WASI by make probe; the
// role of the development server names the wasm command.

import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { expect, test } from "@playwright/test";
import { createWorkspace, fileRow, publishedBytes, saveStatus, signIn } from "./helpers";

const probe = () => readFileSync(fileURLToPath(new URL("../test/fixtures/probe.wasm", import.meta.url)));

test("a module of the workspace runs in the terminal, without network, and one that never ends is stopped", async ({ page }) => {
  test.setTimeout(90_000);
  const errors: string[] = [];
  page.on("pageerror", (err) => errors.push(err.message));

  await signIn(page);
  const id = await createWorkspace(page, { name: `Modules ${Date.now()}` });

  await page.locator('input[type="file"]').setInputFiles([{ name: "probe.wasm", mimeType: "application/wasm", buffer: probe() }]);
  await expect(fileRow(page, "probe.wasm")).toBeVisible();

  const command = page.getByRole("textbox", { name: /Commande/ });
  const output = page.getByRole("log", { name: "Sortie du terminal" });
  const run = async (script: string) => {
    await command.fill(script);
    await command.press("Enter");
  };

  // Not executable yet: the file is data.
  await run("./probe.wasm args tôt-$((1+1)); echo statut-$?");
  await expect(output).toContainText("statut-126");
  await expect(output).not.toContainText("tôt-2");

  await run("chmod +x probe.wasm && echo salut | ./probe.wasm upper && ./probe.wasm args un 'deux mots'");
  await expect(output).toContainText("SALUT");
  await expect(output).toContainText("deux mots");

  // What the module writes is a file of the workspace like another.
  await run("./probe.wasm write produit.txt 'écrit par un module' && echo écrit-$?");
  await expect(output).toContainText("écrit-0");
  await expect(fileRow(page, "produit.txt")).toBeVisible();
  await expect.poll(async () => (await publishedBytes(page, id, "produit.txt"))?.toString("utf8"), { timeout: 15_000 }).toBe("écrit par un module");

  // No network.
  await run("./probe.wasm dial 127.0.0.1:80; echo réseau-$?");
  await expect(output).toContainText("réseau-1");

  // A module that computes without end makes no system call the shell
  // could stop it at: the page restarts the shell past the timeout, and the
  // files stay as the last command left them.
  await run("echo perdu > perdu.txt; ./probe.wasm spin");
  await expect(output).toContainText("the script ran past its timeout", { timeout: 40_000 });
  await run("./probe.wasm args reparti-$((6*7))");
  await expect(output).toContainText("reparti-42");
  await expect(fileRow(page, "produit.txt")).toBeVisible();
  await expect(fileRow(page, "perdu.txt")).toHaveCount(0);
  await expect(saveStatus(page)).toHaveText(/Enregistré/);

  expect(errors).toEqual([]);
});
