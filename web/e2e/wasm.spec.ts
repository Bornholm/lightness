// WebAssembly modules run from the files of a workspace, by the engine of
// the browser. The probe is a Go program built for WASI by make probe; the
// role of the development server names the wasm command.

import { mkdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { expect, test } from "@playwright/test";
import { base, createWorkspace, device, fileRow, publishedBytes, saveStatus, session, signIn, signInNextAs } from "./helpers";
import { gzipSync } from "node:zlib";
import { tar } from "../test/tar";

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

test("the tools of hardness come on first use, in one download", async ({ page }) => {
  const errors: string[] = [];
  page.on("pageerror", (err) => errors.push(err.message));
  const fetched: string[] = [];
  page.on("request", (request) => {
    if (new URL(request.url()).pathname.startsWith("/api/shell-tools/")) fetched.push(request.url());
  });

  await signIn(page);
  const id = await createWorkspace(page, { name: `Outils ${Date.now()}` });

  const command = page.getByRole("textbox", { name: /Commande/ });
  const output = page.getByRole("log", { name: "Sortie du terminal" });
  const run = async (script: string) => {
    await command.fill(script);
    await command.press("Enter");
  };

  // The shell knows them, and has fetched nothing yet. A script that names
  // one, even as command -v does, would fetch it.
  await run("help");
  await expect(output).toContainText("list, test or extract zip archives");
  expect(fetched).toEqual([]);

  await run("printf 'contenu archivé\\n' > note.txt && zip -q archive.zip note.txt && rm note.txt && echo zippé-$?");
  await expect(output).toContainText("zippé-0");
  await expect(fileRow(page, "archive.zip")).toBeVisible();

  // The other tools share the download.
  await run("unzip -q archive.zip && cat note.txt && file archive.zip && printf A | xxd");
  await expect(output).toContainText("contenu archivé");
  await expect(output).toContainText("archive.zip: Zip archive data");
  await expect(output).toContainText("00000000: 41");
  await expect.poll(async () => (await publishedBytes(page, id, "note.txt"))?.toString("utf8"), { timeout: 15_000 }).toBe("contenu archivé\n");
  expect(fetched).toHaveLength(1);

  expect(errors).toEqual([]);
});

test("a module of the directory of definitions is a command of the shell once an administrator turns it on", async ({ page, browser }) => {
  test.setTimeout(90_000);
  const errors: string[] = [];
  page.on("pageerror", (err) => errors.push(err.message));

  const definitions = process.env.E2E_DEFINITIONS_DIR;
  if (!definitions) throw new Error("E2E_DEFINITIONS_DIR is not set: the global setup did not start the server");
  const module = join(definitions, "modules", "sonde");

  // The administrator, on another device.
  const { context, page: admin } = await device(browser);
  await signInNextAs(admin, "root@exemple.fr");
  await signIn(admin);
  await signInNextAs(admin);

  const sync = async () => {
    await admin.goto(base() + "/admin/definitions");
    await admin.getByRole("button", { name: "Synchroniser maintenant" }).click();
  };

  try {
    await admin.goto(base() + "/admin/modules");
    await expect(admin.getByText("Aucun module n'est installé.")).toBeVisible();

    // A file that is no program is refused with its reason, and nothing is applied.
    mkdirSync(module, { recursive: true });
    writeFileSync(join(module, "module.yaml"), "description: Sonde de démonstration\n");
    writeFileSync(join(module, "sonde.wasm"), "pas un module");
    await sync();
    await expect(admin.getByText("Le dossier contient des erreurs")).toBeVisible();
    await expect(admin.getByText(/modules\/sonde.*ce n'est pas un fichier WebAssembly/)).toBeVisible();

    writeFileSync(join(module, "sonde.wasm"), probe());
    await sync();
    await expect(admin.getByText("Définitions appliquées.")).toBeVisible();
    await expect(admin.getByText("module sonde")).toBeVisible();

    await signIn(page);
    const id = await createWorkspace(page, { name: `Catalogue ${Date.now()}` });

    const command = page.getByRole("textbox", { name: /Commande/ });
    const output = page.getByRole("log", { name: "Sortie du terminal" });
    const run = async (script: string) => {
      await command.fill(script);
      await command.press("Enter");
    };

    // A new module waits for the administrator.
    await run("sonde args tôt; echo attente-$?");
    await expect(output).toContainText("attente-127");

    await admin.goto(base() + "/admin/modules");
    await admin.getByRole("button", { name: "Activer sonde" }).click();
    await expect(admin.getByText("Module « sonde » activé.")).toBeVisible();

    await page.reload();
    await expect(saveStatus(page)).toHaveText(/Enregistré/);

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
    // The definitions are those of every test that follows.
    rmSync(join(definitions, "modules"), { recursive: true, force: true });
    await sync();
    await context.close();
  }

  expect(errors).toEqual([]);
});

test("a module of the catalogue reads its base, which stays out of the workspace", async ({ page, browser }) => {
  test.setTimeout(90_000);
  const errors: string[] = [];
  page.on("pageerror", (err) => errors.push(err.message));

  const definitions = process.env.E2E_DEFINITIONS_DIR;
  if (!definitions) throw new Error("E2E_DEFINITIONS_DIR is not set: the global setup did not start the server");
  const module = join(definitions, "modules", "langue");

  const { context, page: admin } = await device(browser);
  await signInNextAs(admin, "root@exemple.fr");
  await signIn(admin);
  await signInNextAs(admin);

  const sync = async () => {
    await admin.goto(base() + "/admin/definitions");
    await admin.getByRole("button", { name: "Synchroniser maintenant" }).click();
  };

  try {
    mkdirSync(module, { recursive: true });
    writeFileSync(join(module, "module.yaml"), "description: Langage de démonstration\nfile: langue.wasm\nbase:\n  path: /usr/local/lib\n  file: lib.tar.gz\n");
    writeFileSync(join(module, "langue.wasm"), probe());
    writeFileSync(join(module, "lib.tar.gz"), gzipSync(tar("langue/lib.txt", "bibliothèque de la langue")));
    await sync();
    await expect(admin.getByText("Définitions appliquées.")).toBeVisible();

    await admin.goto(base() + "/admin/modules");
    await expect(admin.getByText("/usr/local/lib")).toBeVisible();
    await admin.getByRole("button", { name: "Activer langue" }).click();
    await expect(admin.getByText("Module « langue » activé.")).toBeVisible();

    const fetched: string[] = [];
    page.on("request", (request) => {
      if (new URL(request.url()).pathname.startsWith("/api/shell-modules/")) fetched.push(request.url());
    });

    await signIn(page);
    const id = await createWorkspace(page, { name: `Base ${Date.now()}` });
    await expect(saveStatus(page)).toHaveText(/Enregistré/);

    const command = page.getByRole("textbox", { name: /Commande/ });
    const output = page.getByRole("log", { name: "Sortie du terminal" });
    const run = async (script: string) => {
      await command.fill(script);
      await command.press("Enter");
    };

    // Opening the workspace fetched neither the code nor the base: a script
    // that does not name the module fetches nothing either.
    await run("echo sans-module-$?");
    await expect(output).toContainText("sans-module-0");
    expect(fetched).toEqual([]);

    await run("langue cat /usr/local/lib/langue/lib.txt; echo; langue env PYTHONDONTWRITEBYTECODE; echo fin-$?");
    await expect(output).toContainText("bibliothèque de la langue");
    await expect(output).toContainText("fin-0");
    // The code and the base, once each: the page brings the code into the
    // cache before the script, and the shell reads it from there.
    expect(new Set(fetched).size).toBe(2);

    // The base is no file of the workspace: nothing of it is published.
    await run("echo trace > trace.txt");
    await expect.poll(async () => (await publishedBytes(page, id, "trace.txt"))?.toString("utf8"), { timeout: 15_000 }).toBe("trace\n");
    expect(Object.keys((await session(page, id)).manifest).filter((path) => path.includes("langue") || path.includes("usr"))).toEqual([]);
    await expect(fileRow(page, "lib.txt")).toHaveCount(0);
  } finally {
    rmSync(join(definitions, "modules"), { recursive: true, force: true });
    await sync();
    await context.close();
  }

  expect(errors).toEqual([]);
});

test("a module of the catalogue reads the collections of its kind, mounted in its directory", async ({ page, browser }) => {
  test.setTimeout(90_000);
  const errors: string[] = [];
  page.on("pageerror", (err) => errors.push(err.message));

  const definitions = process.env.E2E_DEFINITIONS_DIR;
  if (!definitions) throw new Error("E2E_DEFINITIONS_DIR is not set: the global setup did not start the server");
  const module = join(definitions, "modules", "gabarit");
  const collections = join(definitions, "collections");

  const { context, page: admin } = await device(browser);
  await signInNextAs(admin, "root@exemple.fr");
  await signIn(admin);
  await signInNextAs(admin);

  const sync = async () => {
    await admin.goto(base() + "/admin/definitions");
    await admin.getByRole("button", { name: "Synchroniser maintenant" }).click();
  };

  try {
    mkdirSync(module, { recursive: true });
    writeFileSync(join(module, "module.yaml"), "description: Gabarits de démonstration\nfile: gabarit.wasm\ncollections:\n  kind: gabarit\n  path: /usr/share/gabarit\n");
    writeFileSync(join(module, "gabarit.wasm"), probe());
    mkdirSync(join(collections, "maison", "layouts"), { recursive: true });
    writeFileSync(join(collections, "maison.yaml"), "name: Gabarits maison\nkind: gabarit\n");
    writeFileSync(join(collections, "maison", "layouts", "lettre.html"), "gabarit de la lettre");
    mkdirSync(join(collections, "autre"), { recursive: true });
    writeFileSync(join(collections, "autre.yaml"), "name: Autre genre\nkind: design\n");
    writeFileSync(join(collections, "autre", "charte.md"), "charte");
    await sync();
    await expect(admin.getByText("Définitions appliquées.")).toBeVisible();

    await admin.goto(base() + "/admin/modules");
    await expect(admin.getByText("/usr/share/gabarit/<clé>")).toBeVisible();
    await admin.getByRole("button", { name: "Activer gabarit" }).click();
    await expect(admin.getByText("Module « gabarit » activé.")).toBeVisible();
    await admin.goto(base() + "/admin/collections");
    for (const name of ["Gabarits maison", "Autre genre"]) await admin.getByRole("button", { name: `Activer ${name}` }).click();

    const fetched: string[] = [];
    page.on("request", (request) => {
      if (new URL(request.url()).pathname.includes("/shell-collections/")) fetched.push(request.url());
    });

    await signIn(page);
    const id = await createWorkspace(page, { name: `Gabarits ${Date.now()}` });
    await expect(saveStatus(page)).toHaveText(/Enregistré/);

    const command = page.getByRole("textbox", { name: /Commande/ });
    const output = page.getByRole("log", { name: "Sortie du terminal" });
    const run = async (script: string) => {
      await command.fill(script);
      await command.press("Enter");
    };

    await run("echo sans-module-$?");
    await expect(output).toContainText("sans-module-0");
    expect(fetched).toEqual([]);

    // The collection of its kind is there, the other is not.
    await run("gabarit cat /usr/share/gabarit/maison/layouts/lettre.html; echo; ls /usr/share/gabarit; echo fin-$?");
    await expect(output).toContainText("gabarit de la lettre");
    await expect(output).toContainText("fin-0");
    await expect(output).not.toContainText("autre");
    expect(fetched).toHaveLength(1);

    // Nothing of it is a file of the workspace.
    expect(Object.keys((await session(page, id)).manifest).filter((path) => path.includes("gabarit") || path.includes("usr"))).toEqual([]);
  } finally {
    rmSync(join(definitions, "modules"), { recursive: true, force: true });
    for (const key of ["maison", "autre"]) {
      rmSync(join(collections, key), { recursive: true, force: true });
      rmSync(join(collections, `${key}.yaml`), { force: true });
    }
    await sync();
    await context.close();
  }

  expect(errors).toEqual([]);
});
