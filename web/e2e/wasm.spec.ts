// WebAssembly modules run from the files of a workspace, by the engine of
// the browser. The probe is a Go program built for WASI by make probe; the
// role of the development server names the wasm command.

import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { expect, test } from "@playwright/test";
import { base, createWorkspace, device, fileRow, publishedBytes, saveStatus, signIn, signInNextAs } from "./helpers";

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

test("a module the administrator installs is a command of the shell of every user", async ({ page, browser }) => {
  test.setTimeout(90_000);
  const errors: string[] = [];
  page.on("pageerror", (err) => errors.push(err.message));

  // The administrator, on another device.
  const { context, page: admin } = await device(browser);
  await signInNextAs(admin, "root@exemple.fr");
  await signIn(admin);
  await signInNextAs(admin);

  try {
    await admin.goto(base() + "/admin/modules");
    await expect(admin.getByText("Aucun module n'est installé.")).toBeVisible();

    // A file that is no program is refused with its reason.
    await admin.getByLabel("Commande").fill("sonde");
    await admin.locator('input[name="module"]').setInputFiles([{ name: "faux.wasm", mimeType: "application/wasm", buffer: Buffer.from("pas un module") }]);
    await admin.getByRole("button", { name: "Installer" }).click();
    await expect(admin.getByText("ce n'est pas un fichier WebAssembly")).toBeVisible();

    await admin.getByLabel("Commande").fill("sonde");
    await admin.getByLabel("Description").fill("Sonde de démonstration");
    await admin.locator('input[name="module"]').setInputFiles([{ name: "probe.wasm", mimeType: "application/wasm", buffer: probe() }]);
    await admin.getByRole("button", { name: "Installer" }).click();
    await expect(admin.getByText("Module « sonde » installé.")).toBeVisible();

    await signIn(page);
    const id = await createWorkspace(page, { name: `Catalogue ${Date.now()}` });

    const command = page.getByRole("textbox", { name: /Commande/ });
    const output = page.getByRole("log", { name: "Sortie du terminal" });
    const run = async (script: string) => {
      await command.fill(script);
      await command.press("Enter");
    };

    // A command like another: in a pipeline, with the files of the workspace.
    await run("echo catalogue | sonde upper && sonde write note.txt 'par la sonde' && echo fait-$((2+3))");
    await expect(output).toContainText("CATALOGUE");
    await expect(output).toContainText("fait-5");
    await expect(fileRow(page, "note.txt")).toBeVisible();
    await expect.poll(async () => (await publishedBytes(page, id, "note.txt"))?.toString("utf8"), { timeout: 15_000 }).toBe("par la sonde");

    await run("help sonde");
    await expect(output).toContainText("Sonde de démonstration");

    // Disabled, the command is gone at the next load of the page.
    await admin.getByRole("button", { name: "Désactiver sonde" }).click();
    await expect(admin.getByText("Module « sonde » désactivé.")).toBeVisible();

    await page.reload();
    await expect(saveStatus(page)).toHaveText(/Enregistré/);
    await run("sonde args encore; echo statut-$?");
    await expect(output).toContainText("statut-127");
  } finally {
    // The catalogue is the one of every test that follows.
    await admin.goto(base() + "/admin/modules");
    const remove = admin.getByRole("button", { name: "Supprimer sonde" });
    if (await remove.count()) await remove.click();
    await context.close();
  }

  expect(errors).toEqual([]);
});
