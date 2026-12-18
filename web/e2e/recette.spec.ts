// Acceptance run AC-13: the nominal journey "Analyse d'un CSV" of the
// specification, on two devices of the same analyst, then the variant of a
// model withdrawn by the administrator.
//
// The fake model of the development server plays the analysis from the
// results of the tools: the shell of the browser lists the products and sums
// the amounts, and the diagram and the report show what it computed.

import { expect, test } from "@playwright/test";
import {
  DEMO_MODEL,
  SPARE_MODEL,
  base,
  block,
  conversation,
  createWorkspace,
  device,
  fileRow,
  published,
  publishedBytes,
  saveStatus,
  send,
  session,
  signIn,
  signInNextAs,
} from "./helpers";

const products = [
  ["Pommes", "Fruits"],
  ["Poires", "Fruits"],
  ["Fraises", "Fruits"],
  ["Carottes", "Légumes"],
  ["Poireaux", "Légumes"],
  ["Tomates", "Légumes"],
  ["Riz", "Épicerie"],
  ["Pâtes", "Épicerie"],
  ["Café", "Épicerie"],
] as const;
const months = ["2026-01", "2026-02", "2026-03", "2026-04"];

/** Thirty-six lines of sales, and the totals by category they make. */
function sales() {
  const lines = ["produit,catégorie,mois,montant"];
  const totals = new Map<string, number>();
  let i = 0;
  for (const month of months) {
    for (const [product, category] of products) {
      const amount = 40 + ((i++ * 37) % 90);
      lines.push(`${product},${category},${month},${amount}`);
      totals.set(category, (totals.get(category) ?? 0) + amount);
    }
  }
  return { csv: lines.join("\n") + "\n", totals };
}

test("AC-13: analysis of a CSV, then the same workspace on a second device", async ({ browser }) => {
  test.setTimeout(120_000);
  const { csv, totals } = sales();
  const errors: string[] = [];

  // 1. OIDC sign-in; the affiliation rule makes the analyst.
  const one = await device(browser);
  one.page.on("pageerror", (err) => errors.push(err.message));
  await signIn(one.page);

  // 2. An allowed location, the template "Analyse CSV", a model.
  await expect(one.page.getByLabel("Emplacement de stockage")).toHaveValue(/.+/);
  const id = await createWorkspace(one.page, { name: `Ventes ${Date.now()}`, template: "Analyse CSV (v1)", model: DEMO_MODEL });
  const page = one.page;
  await expect(fileRow(page, "AGENTS.md")).toBeVisible();
  // The folders start folded.
  await expect(fileRow(page, "data/LISEZMOI.md")).toHaveCount(0);
  await page.getByRole("button", { name: "Dossier data" }).click();
  await expect(fileRow(page, "data/LISEZMOI.md")).toBeVisible();
  expect(await published(page, id, "AGENTS.md")).toContain("rapport.md");

  // 3. The CSV is imported, the analysis asked for.
  await page.locator('input[type="file"]').setInputFiles([{ name: "ventes.csv", mimeType: "text/csv", buffer: Buffer.from(csv) }]);
  await expect(fileRow(page, "ventes.csv")).toBeVisible();
  await expect.poll(() => published(page, id, "ventes.csv")).toBe(csv);
  await send(page, "Analyse ventes.csv : quels montants ?");

  // 4. The agent read the file, had the shell list the products, and asks
  // how to group them. The turn waits for the answer.
  const question = block(page, "ask");
  await expect(question).toContainText("En attente de votre réponse");
  const qcm = page.frameLocator('iframe[title="QCM : ask"]');
  await expect(qcm.getByRole("group", { name: /Le fichier compte 9 produits \(Café, Carottes, Fraises,/ })).toBeVisible();
  expect((await session(page, id)).turn.status).toBe("waiting_interaction");
  await qcm.getByRole("radio", { name: "Par catégorie" }).check();
  await qcm.getByRole("button", { name: "Répondre" }).click();
  await expect(question).toContainText("Répondu");

  // 5. The diagram shows the totals the shell computed, then the report.
  const diagram = page.frameLocator('iframe[title="Diagramme : show"]');
  await expect(diagram.locator("figcaption")).toHaveText("Montant total par catégorie");
  for (const [category, total] of totals) {
    await expect(diagram.getByRole("row", { name: new RegExp(`^${category} `) })).toHaveText(new RegExp(`${category}\\s*${groupDigits(total)}`));
  }
  await expect(conversation(page).getByText("Le rapport est dans rapport.md.")).toBeVisible();
  await expect(fileRow(page, "rapport.md")).toBeVisible();
  await expect.poll(async () => (await session(page, id)).turn.status).toBe("done");
  const report = (await published(page, id, "rapport.md"))!;
  for (const [category, total] of totals) expect(report).toContain(`| ${category} | ${total} |`);

  // The PDF of the report: the tool gets the Markdown of rapport.md, and the
  // file it produces is saved through the card.
  const tool = ((await session(page, id)).tools ?? []).find((t: any) => t.spec?.name === "documents_render_pdf");
  expect(tool, "the PDF plugin is not in the catalog: run make plugins").toBeTruthy();
  await send(page, "PDF du rapport");
  if (tool.confirm) await conversation(page).getByRole("button", { name: "Autoriser" }).click();
  const offered = conversation(page).locator("section[data-offered]").last();
  await offered.getByRole("button", { name: "Enregistrer dans le workspace" }).click();
  await expect(offered.getByRole("status")).toContainText("Enregistré dans");
  await expect.poll(async () => (await session(page, id)).turn.status).toBe("done");
  const calls = (await session(page, id)).messages.flatMap((m: any) => m.tool_calls ?? []);
  const render = calls.find((c: any) => (c.name ?? c.function?.name) === "documents_render_pdf");
  expect(JSON.parse(render.arguments ?? render.function.arguments).markdown).toBe(report);
  const pdfPath = Object.keys((await session(page, id)).manifest).find((p) => p.endsWith(".pdf"));
  expect(pdfPath).toBeTruthy();

  // 6. Another device: a new sign-in, a new storage.
  const two = await device(browser);
  two.page.on("pageerror", (err) => errors.push(err.message));
  await signIn(two.page);
  await two.page.goto(`${base()}/w/${id}`);
  const other = two.page;

  // The conversation, the diagram as it was drawn, the files.
  await expect(conversation(other).getByText("Analyse ventes.csv : quels montants ?")).toBeVisible();
  await expect(conversation(other).getByText("Le PDF du rapport est prêt.")).toBeVisible();
  const again = other.frameLocator('iframe[title="Diagramme : show"]');
  await expect(again.locator("figcaption")).toHaveText("Montant total par catégorie");
  await expect(again.locator("svg")).toBeVisible();
  await expect(fileRow(other, "rapport.md")).toBeVisible();
  await expect(fileRow(other, pdfPath!)).toBeVisible();
  expect(await published(other, id, "rapport.md")).toBe(report);
  const pdf = (await publishedBytes(other, id, pdfPath!))!;
  expect(pdf.subarray(0, 5).toString("latin1")).toBe("%PDF-");

  // The model chosen on the first device.
  await expect(other.getByRole("combobox", { name: "Modèle" })).toHaveText(new RegExp(DEMO_MODEL.split(" · ")[0]!));
  const selected = await other.getByRole("combobox", { name: "Modèle" }).evaluate((s: HTMLSelectElement) => s.selectedOptions[0]?.textContent);
  expect(selected).toBe(DEMO_MODEL);

  // Read only until it takes the writing over; then the first device is.
  await expect(saveStatus(other)).toHaveText(/Lecture seule/);
  await expect(other.getByRole("textbox", { name: "Message" })).toHaveAttribute("readonly", "");
  await other.getByRole("button", { name: "Reprendre l'écriture ici" }).click();
  await expect(saveStatus(other)).toHaveText(/Enregistré · révision/);
  const command = page.getByRole("textbox", { name: /Commande/ });
  await command.fill("echo tard > tard.txt");
  await command.press("Enter");
  await expect(saveStatus(page)).toHaveText(/Lecture seule/);
  expect(await published(page, id, "tard.txt")).toBeNull();

  expect(errors).toEqual([]);
  await one.context.close();
  await two.context.close();
});

test("a withdrawn model: the conversation stays readable and the next send asks for another", async ({ browser }) => {
  const analyst = await device(browser);
  const page = analyst.page;
  await signIn(page);
  const id = await createWorkspace(page, { name: `Retrait ${Date.now()}`, model: SPARE_MODEL });
  await send(page, "bonjour");
  await expect(conversation(page).getByText("Vous avez dit : bonjour")).toBeVisible();

  const admin = await device(browser);
  try {
    // The administrator turns the model off.
    await signInNextAs(admin.page, "root@exemple.fr");
    await signIn(admin.page);
    await toggleModel(admin.page, "Modèle d'appoint", "Désactiver");

    // The open page: the send is refused and points at the picker.
    await send(page, "encore");
    const picker = page.getByRole("combobox", { name: "Modèle" });
    await expect(page.getByText("Ce modèle n'est plus disponible pour vous. Choisissez-en un autre.")).toBeVisible();
    await expect(picker).toHaveAttribute("aria-invalid", "true");
    await expect(conversation(page).getByText("Vous avez dit : bonjour")).toBeVisible();

    // After a reload too, the conversation is there and the picker asks.
    await page.reload();
    await expect(conversation(page).getByText("Vous avez dit : bonjour")).toBeVisible();
    await expect(picker.locator("option:checked")).toHaveText("Modèle indisponible, choisissez-en un");
    await send(page, "encore");
    await expect(page.getByText("Ce modèle n'est plus disponible pour vous. Choisissez-en un autre.")).toBeVisible();

    // Another model, and the conversation goes on.
    await picker.selectOption({ label: DEMO_MODEL });
    await expect(picker).not.toHaveAttribute("aria-invalid", "true");
    await send(page, "encore");
    await expect(conversation(page).getByText("Vous avez dit : encore")).toBeVisible();
    expect((await session(page, id)).turn.status).toBe("done");
  } finally {
    await toggleModel(admin.page, "Modèle d'appoint", "Activer");
    await signInNextAs(admin.page);
    await admin.context.close();
    await analyst.context.close();
  }
});

async function toggleModel(page: import("@playwright/test").Page, label: string, action: "Activer" | "Désactiver") {
  await page.goto(base() + "/admin/llm");
  const toggle = page.getByRole("switch", { name: `Activé : ${label}`, exact: true });
  await expect(toggle).toHaveAttribute("aria-checked", action === "Activer" ? "false" : "true");
  await toggle.click();
  await expect(page.getByText(`Modèle « ${label} » mis à jour.`)).toBeVisible();
  await expect(page.getByRole("switch", { name: `Activé : ${label}`, exact: true })).toHaveAttribute(
    "aria-checked",
    action === "Activer" ? "true" : "false",
  );
}

/** A number as the diagram writes it, in French, digits grouped by three. */
function groupDigits(value: number): string {
  return String(value).replace(/\B(?=(\d{3})+(?!\d))/g, "\\s?");
}
