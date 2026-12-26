// The Web extensions in a real browser, against the development server: it
// installs the packages of dist/extensions and dist/test-extensions, and
// its fake model calls a tool of an extension on a keyword ("qcm",
// "formulaire", "diagramme", "sonde").

import { expect, test, type Page } from "@playwright/test";
import { DEMO_MODEL, pickModel, openCreation } from "./helpers";

const base = () => {
  const url = process.env.E2E_BASE_URL;
  if (!url) throw new Error("E2E_BASE_URL is not set: the global setup did not start the server");
  return url;
};

async function open(page: Page, name: string): Promise<string> {
  await page.goto(base() + "/");
  await page.getByRole("link", { name: /Continuer avec/ }).click();
  await expect(page.getByRole("heading", { name: "Mes workspaces" })).toBeVisible();
  await openCreation(page);
  await page.getByLabel("Nom", { exact: true }).fill(`${name} ${Date.now()}`);
  await pickModel(page, page.getByRole("combobox", { name: "Modèle LLM" }), DEMO_MODEL);
  await page.getByRole("button", { name: "Créer le workspace" }).click();
  await page.waitForURL(/\/w\/[0-9a-f-]+/);
  await expect(page.locator("[data-save]")).toHaveText(/Enregistré · révision 1/);
  return new URL(page.url()).pathname.split("/")[2];
}

const conversation = (page: Page) => page.getByRole("log", { name: "Conversation" });

async function send(page: Page, text: string) {
  const box = page.getByRole("textbox", { name: "Message" });
  await box.fill(text);
  await box.press("Enter");
}

async function session(page: Page, id: string) {
  const response = await page.request.get(`${base()}/api/workspaces/${id}/session?holder=e2e-check`);
  expect(response.ok()).toBeTruthy();
  return await response.json();
}

/** The results the server recorded for the calls of a tool. */
async function results(page: Page, id: string, tool: string) {
  return (await session(page, id)).messages.filter((m: any) => m.role === "tool" && m.tool_name === tool);
}

const block = (page: Page, tool: string) => conversation(page).locator(`section[data-interaction="${tool}"]`).last();

test("QCM: the question survives a reload, is answered once, and stays read only (AC-08)", async ({ page }) => {
  const errors: string[] = [];
  page.on("pageerror", (err) => errors.push(err.message));
  const id = await open(page, "QCM");

  await send(page, "pose-moi un qcm");
  const question = block(page, "ask");
  await expect(question).toContainText("Réponse attendue");
  let frame = page.frameLocator('iframe[title="QCM : ask"]');
  await expect(frame.getByRole("group", { name: "Quel format préférez-vous pour le rapport ?" })).toBeVisible();
  // The turn waits for the answer: Stop takes the place of Send.
  await expect(page.getByRole("button", { name: "Envoyer", exact: true })).toHaveCount(0);
  await expect(page.getByRole("button", { name: "Arrêter le tour" })).toBeEnabled();

  // The frame is sandboxed without its own origin.
  const box = page.locator('iframe[title="QCM : ask"]');
  await expect(box).toHaveAttribute("sandbox", "allow-scripts");

  // The frame follows its content, when it grows and when it shrinks.
  const height = () => box.evaluate((el) => el.clientHeight);
  const before = await height();
  await frame.locator("main").evaluate((el) => {
    const extra = document.createElement("div");
    extra.id = "extra";
    extra.style.height = "120px";
    el.append(extra);
  });
  await expect.poll(height).toBeGreaterThan(before + 100);
  await frame.locator("#extra").evaluate((el) => el.remove());
  await expect.poll(height).toBe(before);

  // After a reload, the question is still there and still waits.
  await page.reload();
  await expect(block(page, "ask")).toContainText("Réponse attendue");
  frame = page.frameLocator('iframe[title="QCM : ask"]');
  await frame.getByRole("radio", { name: "PDF" }).check();
  await frame.getByRole("button", { name: "Répondre" }).click();

  // The turn resumes once and the model gets the answer.
  await expect(conversation(page).getByText('{"selected":["pdf"]}').first()).toBeVisible();
  await expect(block(page, "ask")).toContainText("Répondu");
  await expect(frame.getByRole("radio", { name: "PDF" })).toBeChecked();
  await expect(frame.getByRole("radio", { name: "PDF" })).toBeDisabled();
  await expect(frame.getByText("Réponse envoyée : PDF.")).toBeVisible();

  // The same answer sent again is a replay: one event, one resumption.
  const state = await session(page, id);
  const interaction = state.interactions.find((i: any) => i.tool === "qcm_ask");
  const csrf = await page.locator("#app").getAttribute("data-csrf");
  const again = await page.request.post(`${base()}/api/workspaces/${id}/interactions/${interaction.id}/answer`, {
    headers: { "X-CSRF-Token": csrf ?? "" },
    data: { holder: "e2e-other", response: { selected: ["pdf"] } },
  });
  expect(again.status()).toBe(200);
  expect((await again.json()).replayed).toBe(true);

  await expect.poll(async () => (await session(page, id)).turn.status).toBe("done");
  expect(await results(page, id, "qcm_ask")).toHaveLength(1);
  expect((await session(page, id)).messages.filter((m: any) => m.role === "assistant" && m.content.startsWith("Résultat de l'outil"))).toHaveLength(1);
  expect(errors).toEqual([]);
});

test("form: an invalid answer shows the error and does not resume, a valid one does", async ({ page }) => {
  const id = await open(page, "Formulaire");
  await send(page, "un formulaire, s'il te plaît");
  const form = page.frameLocator('iframe[title="Formulaire : ask"]');
  await expect(form.getByRole("heading", { name: "Inscription à l'atelier" })).toBeVisible();

  await form.getByLabel("Nom (obligatoire)").fill("Alice");
  await form.getByLabel("Âge (obligatoire)").fill("12");
  await form.getByRole("button", { name: "Envoyer" }).click();

  // The refusal of the server, next to the request and in the form.
  await expect(block(page, "ask").getByRole("alert")).toContainText("ne correspond pas");
  await expect(form.getByLabel("Âge (obligatoire)")).toHaveAttribute("aria-invalid", "true");
  await expect(block(page, "ask")).toContainText("Réponse attendue");
  expect((await session(page, id)).turn.status).toBe("waiting_interaction");
  expect(await results(page, id, "form_ask")).toHaveLength(0);

  await form.getByLabel("Âge (obligatoire)").fill("30");
  await form.getByLabel("Niveau").selectOption({ label: "confirmé" });
  await form.getByRole("button", { name: "Envoyer" }).click();
  await expect(block(page, "ask")).toContainText("Répondu");
  await expect(block(page, "ask").getByRole("alert")).toHaveCount(0);
  await expect.poll(async () => (await session(page, id)).turn.status).toBe("done");
  const recorded = await results(page, id, "form_ask");
  expect(recorded).toHaveLength(1);
  expect(JSON.parse(recorded[0].content)).toEqual({ nom: "Alice", age: 30, niveau: "confirmé", newsletter: false });
});

test("diagram: shown without blocking the turn, with its text version", async ({ page }) => {
  const id = await open(page, "Diagramme");
  await send(page, "fais un diagramme");
  const diagram = page.frameLocator('iframe[title="Diagramme : show"]');
  await expect(diagram.locator("figcaption")).toHaveText("Circuit de validation");
  await expect(diagram.locator("svg")).toBeVisible();

  // The text version is in the document for a screen reader, and shown on demand.
  await expect(diagram.locator("#text-version")).toContainText("Rédaction vers Relecture : soumet");
  await diagram.getByRole("button", { name: "Afficher la version texte" }).click();
  await expect(diagram.getByRole("button", { name: "Masquer la version texte" })).toHaveAttribute("aria-expanded", "true");
  await expect(diagram.getByText("Relecture vers Rédaction : corrige")).toBeVisible();

  await expect(block(page, "show")).toContainText("Affiché");
  await expect.poll(async () => (await session(page, id)).turn.status).toBe("done");
  await expect(page.getByRole("textbox", { name: "Message" })).toBeEditable();
});

test("fallback: with the frame blocked, the pending request shows and Cancel closes the wait (EXT-05)", async ({ page }) => {
  const id = await open(page, "Secours");
  await page.route("**/ext/qcm/**", (route) => route.abort());

  await send(page, "qcm");
  const question = block(page, "ask");
  await expect(question).toContainText("ne répond pas", { timeout: 20_000 });
  await expect(question).toContainText("Quel format préférez-vous pour le rapport ?");
  await expect(question).toContainText("Réponse attendue");

  await question.getByRole("button", { name: "Annuler la demande" }).click();
  await expect(question).toContainText("Annulé");
  await expect.poll(async () => (await session(page, id)).turn.status).toBe("done");
  const recorded = await results(page, id, "qcm_ask");
  expect(recorded).toHaveLength(1);
  expect(recorded[0].tool_status).toBe("interrupted");
});

test("isolation: the frame reaches neither the network, nor the cookies, nor the page, nor what it was not granted (EXT-03)", async ({ page }) => {
  await open(page, "Isolation");

  // The panel and the action of the probe are there, with who provides them.
  await page.getByRole("button", { name: "Extensions" }).click();
  await expect(page.getByRole("heading", { name: "Sonde" })).toBeVisible();
  await expect(page.frameLocator('iframe[title="Sonde (Sonde d\'isolation)"]').getByText("Panneau de la sonde chargé.")).toBeVisible();
  await page.getByRole("button", { name: "Sonder" }).click();
  await expect(page.getByText("La sonde répond.")).toBeVisible();

  await send(page, "lance la sonde");
  const probe = page.frameLocator("iframe[title=\"Sonde d'isolation : check\"]");
  await expect(probe.locator('[data-check="fetch"]')).toHaveText(/^fetch = refusé/);
  await expect(probe.locator('[data-check="cookie"]')).toHaveText(/^cookie = (refusé|permis: "")/);
  await expect(probe.locator('[data-check="parent"]')).toHaveText(/^parent = refusé/);
  await expect(probe.locator('[data-check="storage"]')).toHaveText(/^storage = refusé/);
  await expect(probe.locator('[data-check="files.write"]')).toHaveText("files.write = refusé: capability_denied");
});

test("a fourth kind of block, built with the SDK only, works like the others (AC-12)", async ({ page }) => {
  const id = await open(page, "Notation");
  await send(page, "une notation");
  const rating = page.frameLocator('iframe[title="Échelle de notation : ask"]');
  // Sent without a score: the error shows, and what was typed stays.
  await rating.getByRole("textbox", { name: "Commentaire (facultatif)" }).fill("Clair.");
  await rating.getByRole("button", { name: "Noter" }).click();
  await expect(rating.getByRole("alert")).toHaveText("Choisissez une note.");
  await expect(rating.getByRole("textbox", { name: "Commentaire (facultatif)" })).toHaveValue("Clair.");
  await rating.getByRole("radio", { name: "4" }).check();
  await rating.getByRole("button", { name: "Noter" }).click();
  await expect(rating.getByText("Note envoyée : 4 sur 5.")).toBeVisible();
  await expect.poll(async () => (await session(page, id)).turn.status).toBe("done");
  expect(JSON.parse((await results(page, id, "rating_ask"))[0].content)).toEqual({ score: 4, comment: "Clair." });
});

test("PDF: a file produced by a server tool is offered, then saved through the guard", async ({ page }) => {
  const id = await open(page, "PDF");
  const tools = (await session(page, id)).tools ?? [];
  test.skip(
    !tools.some((t: any) => t.spec?.name === "documents_render_pdf"),
    "the development server has no PDF plugin yet: documents_render_pdf is not in the catalog",
  );

  await send(page, "pdf");
  const tool = tools.find((t: any) => t.spec.name === "documents_render_pdf");
  if (tool.confirm) await conversation(page).getByRole("button", { name: "Autoriser" }).click();
  const offered = conversation(page).locator("section[data-offered]").first();
  await expect(offered).toContainText("n'existe que dans cet onglet");
  await offered.getByRole("button", { name: "Enregistrer dans le workspace" }).click();
  await expect(offered.getByRole("status")).toContainText("Enregistré dans");
});
