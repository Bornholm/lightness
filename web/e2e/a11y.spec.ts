// Accessibility of the main journey, WCAG 2.2 AA: axe on the pages and
// states of the workspace application and inside the frames of the three
// reference extensions, then what axe cannot see: the order of the focus,
// its visibility, the announcement of errors, Stop reached with the keyboard
// during a turn, and the text version of the diagram.
//
// The server pages (templ) are audited too, and reported, without failing:
// they are not part of the application of web/.

import AxeBuilder from "@axe-core/playwright";
import { expect, test, type Page } from "@playwright/test";
import { block, conversation, createWorkspace, pickModel, send, session, signIn, signInNextAs, base, openCreation } from "./helpers";

const TAGS = ["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"];
const BLOCKING = ["serious", "critical"];

type Count = Record<"critical" | "serious" | "moderate" | "minor", number>;

/** Runs axe, frames included, prints what it found and returns it. */
async function audit(page: Page, name: string) {
  const results = await new AxeBuilder({ page }).withTags(TAGS).analyze();
  const count: Count = { critical: 0, serious: 0, moderate: 0, minor: 0 };
  const lines: string[] = [];
  for (const violation of results.violations) {
    count[(violation.impact ?? "minor") as keyof Count] += violation.nodes.length;
    for (const node of violation.nodes) {
      lines.push(`  ${violation.impact} ${violation.id}: ${JSON.stringify(node.target)} ${node.failureSummary?.split("\n").slice(1).join(" ").trim() ?? ""}`);
    }
  }
  // What axe checked inside frames, to know they were reached, and what it
  // could not decide (contrast over an image, for instance).
  const framed = new Set(results.passes.flatMap((r) => r.nodes.filter((n) => n.target.length > 1).map((n) => JSON.stringify(n.target[0]))));
  const unsure = results.incomplete.map((r) => `${r.id} (${r.nodes.length})`).join(", ") || "rien";
  for (const r of results.incomplete) for (const node of r.nodes) lines.push(`  à vérifier ${r.id}: ${JSON.stringify(node.target)}`);
  console.log(
    `[axe] ${name}: critical ${count.critical}, serious ${count.serious}, moderate ${count.moderate}, minor ${count.minor}; ` +
      `cadres vérifiés ${framed.size}; à vérifier à la main : ${unsure}\n${lines.join("\n")}`,
  );
  return results.violations;
}

/** Fails on what is serious or critical. */
async function expectAccessible(page: Page, name: string) {
  const blocking = (await audit(page, name)).filter((v) => BLOCKING.includes(v.impact ?? ""));
  expect(blocking.map((v) => `${v.id}: ${v.nodes.map((n) => JSON.stringify(n.target)).join(", ")}`), name).toEqual([]);
}

test("axe: home, creation and the states of the workspace page", async ({ page }) => {
  await signIn(page);
  await expectAccessible(page, "accueil et création");

  const id = await createWorkspace(page, { name: `Accessibilité ${Date.now()}` });
  await expect(page.getByText("Ce workspace ne contient aucun fichier.").or(page.getByRole("list", { name: "Fichiers du workspace" }))).toBeVisible();
  await expectAccessible(page, "workspace vide");

  await send(page, "écris notes.md: bonjour");
  await expect(conversation(page).locator(".tool-status").first()).toHaveText("ok");
  await expect.poll(async () => (await session(page, id)).turn.status).toBe("done");
  await send(page, "un message ordinaire");
  await expect(conversation(page).getByText("Vous avez dit : un message ordinaire")).toBeVisible();
  await expectAccessible(page, "workspace avec conversation");

  // A pending request, with the QCM frame.
  await send(page, "un qcm");
  await expect(block(page, "ask")).toContainText("En attente de votre réponse");
  await expect(page.frameLocator('iframe[title="QCM : ask"]').getByRole("button", { name: "Répondre" })).toBeVisible();
  await expectAccessible(page, "interaction en attente (QCM)");
});

test("axe: an error shown in the workspace page", async ({ page }) => {
  await signIn(page);
  await openCreation(page);
  await page.getByLabel("Nom", { exact: true }).fill(`Sans modèle ${Date.now()}`);
  await pickModel(page, page.getByRole("combobox", { name: "Modèle LLM" }), "Choisir plus tard");
  await page.getByRole("button", { name: "Créer le workspace" }).click();
  await page.waitForURL(/\/w\/[0-9a-f-]+/);
  await send(page, "bonjour");
  await expect(page.getByRole("alert").filter({ hasText: "Choisissez un modèle" })).toBeVisible();
  await expectAccessible(page, "erreur affichée");
});

test("axe: inside the frames of the form and of the diagram", async ({ page }) => {
  await signIn(page);
  await createWorkspace(page, { name: `Cadres ${Date.now()}` });

  await send(page, "un formulaire");
  const form = page.frameLocator('iframe[title="Formulaire : ask"]');
  await expect(form.getByRole("heading", { name: "Inscription à l'atelier" })).toBeVisible();
  await expectAccessible(page, "formulaire");
  await form.getByLabel("Nom (obligatoire)").fill("Alice");
  await form.getByLabel("Âge (obligatoire)").fill("12");
  await form.getByRole("button", { name: "Envoyer" }).click();
  await expect(block(page, "ask").getByRole("alert")).toContainText("ne correspond pas");
  await expectAccessible(page, "formulaire refusé");
  await form.getByLabel("Âge (obligatoire)").fill("30");
  await form.getByRole("button", { name: "Envoyer" }).click();
  await expect(block(page, "ask")).toContainText("Répondu");

  await send(page, "des barres");
  await expect(page.frameLocator('iframe[title="Diagramme : show"]').locator("figcaption")).toHaveText("Fichiers par dossier");
  await send(page, "un diagramme");
  await expect(page.frameLocator('iframe[title="Diagramme : show"]').last().locator("figcaption")).toHaveText("Circuit de validation");
  await expectAccessible(page, "diagrammes");
});

test("keyboard: order, visible focus, announced errors, Stop during a turn", async ({ page }) => {
  await signIn(page);
  await createWorkspace(page, { name: `Clavier ${Date.now()}` });

  // Unfolding the terminal put the focus on it: the page is loaded again,
  // so that the walk starts from its top. The terminal stays unfolded.
  await page.reload();
  await expect(page.locator("[data-save]")).toHaveText(/Enregistré/);

  // The order of the focus follows the page: the skip link first, then the
  // header, the activity bar, the files, the terminal and the conversation.
  const order: string[] = [];
  const unseen: string[] = [];
  for (let i = 0; i < 40; i++) {
    await page.keyboard.press("Tab");
    const step = await page.evaluate(() => {
      const el = document.activeElement as HTMLElement | null;
      if (!el || el === document.body) return null;
      // The focus is visible when the element or one of its two closest
      // containers looks different focused and not: outline, ring, border
      // or background.
      const look = () =>
        [el, el.parentElement, el.parentElement?.parentElement].filter((node): node is HTMLElement => !!node).map((node) => {
          const style = getComputedStyle(node);
          return [style.outlineStyle, style.outlineWidth, style.outlineColor, style.boxShadow, style.borderColor, style.backgroundColor].join("|");
        }).join("/");
      const focused = look();
      el.blur();
      const blurred = look();
      el.focus();
      const name = el.getAttribute("aria-label") || el.textContent?.trim() || el.getAttribute("title") || el.tagName;
      const zone = el.matches(".ws-side > .splitter") ? "poignée" : el.closest("header") ? "en-tête" : el.closest(".ws-activity") ? "activité" : el.closest(".ws-chat") ? "conversation" : el.closest(".ws-side-files") ? "fichiers" : el.closest(".ws-side-terminal") ? "terminal" : "autre";
      return { name: name.slice(0, 40), zone, visible: focused !== blurred };
    });
    if (!step) continue;
    order.push(step.zone);
    if (!step.visible) unseen.push(step.name);
  }
  // The handle of the side column sits on its edge, after what it holds.
  const walked = order.filter((zone) => zone !== "poignée");
  const zones = walked.filter((zone, i) => zone !== walked[i - 1]);
  expect(zones.slice(0, 6)).toEqual(["autre", "en-tête", "activité", "fichiers", "terminal", "conversation"]);
  expect(unseen, "focus without a visible indicator").toEqual([]);

  // Stop is reached with the keyboard while a script runs, and stops it.
  await send(page, "shell: while true; do :; done");
  // It sits where Send was, right after the field of the message.
  const stop = page.getByRole("button", { name: "Arrêter le tour" });
  await expect(conversation(page).locator(".tool-status")).toHaveText("en cours…");
  await expect(stop).toBeEnabled();
  await page.getByRole("textbox", { name: "Message" }).focus();
  for (let i = 0; i < 10 && !(await stop.evaluate((el) => el === document.activeElement)); i++) await page.keyboard.press("Tab");
  await expect(stop).toBeFocused();
  await page.keyboard.press("Enter");
  await expect(page.getByRole("status").filter({ hasText: "Tour arrêté." })).toBeVisible();

  // An error is announced: a role that assistive technologies read out, and
  // the field points at it.
  await page.getByRole("button", { name: "Ajouter", exact: true }).click();
  await page.getByRole("button", { name: "Nouveau fichier" }).click();
  const path = page.getByRole("textbox", { name: "Nom du nouveau fichier" });
  await expect(path).toBeFocused();
  await page.keyboard.type("../hors.txt");
  await page.keyboard.press("Enter");
  await expect(page.getByRole("alert").filter({ hasText: "Chemin invalide" })).toBeVisible();
  await expect(path).toHaveAttribute("aria-invalid", "true");
  await expect(path).toHaveAccessibleDescription(/Chemin invalide/);
});

test("the diagram has a text version", async ({ page }) => {
  await signIn(page);
  await createWorkspace(page, { name: `Diagramme ${Date.now()}` });
  await send(page, "des barres");
  const diagram = page.frameLocator('iframe[title="Diagramme : show"]');
  await expect(diagram.locator("svg")).toHaveAttribute("aria-hidden", "true");
  await expect(diagram.getByRole("table")).toContainText("docs");
  await expect(diagram.getByRole("row", { name: /src\s+30/ })).toBeAttached();
  await diagram.getByRole("button", { name: "Afficher la version texte" }).press("Enter");
  await expect(diagram.getByRole("button", { name: "Masquer la version texte" })).toBeFocused();
  await expect(diagram.getByRole("table")).toBeVisible();
});

test("axe on the server pages: reported, not enforced", async ({ browser }) => {
  test.setTimeout(120_000);
  const anonymous = await browser.newContext();
  const visitor = await anonymous.newPage();
  await visitor.goto(base() + "/");
  await audit(visitor, "page serveur : connexion");
  await anonymous.close();

  const analyst = await browser.newContext();
  const page = await analyst.newPage();
  await signIn(page);
  await audit(page, "page serveur : accueil et création");
  const id = await createWorkspace(page, { name: `Pages serveur ${Date.now()}` });
  await page.goto(`${base()}/w/${id}/settings`);
  await audit(page, "page serveur : paramètres du workspace");
  await analyst.close();

  const context = await browser.newContext();
  const admin = await context.newPage();
  try {
    await signInNextAs(admin, "root@exemple.fr");
    await signIn(admin);
    const paths = ["/admin", "/admin/affiliations", "/admin/policies", "/admin/policies/instance", "/admin/policies/role/analyst", "/admin/llm"];
    paths.push("/admin/storages", "/admin/read-locations", "/admin/definitions", "/admin/collections", "/admin/templates", "/admin/skills", "/admin/extensions", "/admin/tools", "/admin/modules", "/admin/users", "/admin/mcp", "/admin/audit", "/connections");
    for (const path of paths) {
      const response = await admin.goto(base() + path);
      if (!response || response.status() >= 400) {
        console.log(`[axe] ${path}: ${response?.status()}`);
        continue;
      }
      await audit(admin, `page serveur : ${path}`);
    }
  } finally {
    await signInNextAs(admin);
    await context.close();
  }
});

test("theme: dark and light, kept from page to page, followed by the frames of the extensions", async ({ page }) => {
  await signIn(page);
  const root = page.locator("html");
  await expect(root).toHaveAttribute("data-theme", "light");
  await page.getByRole("button", { name: "Passer au thème sombre" }).click();
  await expect(root).toHaveAttribute("data-theme", "dark");
  await expectAccessible(page, "accueil et création, thème sombre");

  // The choice is kept in the browser: the workspace page opens dark.
  const id = await createWorkspace(page, { name: `Thème ${Date.now()}` });
  await expect(root).toHaveAttribute("data-theme", "dark");
  await send(page, "écris notes.md: bonjour");
  await expect(conversation(page).locator(".tool-status").first()).toHaveText("ok");
  await expect.poll(async () => (await session(page, id)).turn.status).toBe("done");
  await page.getByRole("button", { name: "Ouvrir notes.md" }).click();
  await expect(page.locator(".editor-preview")).toHaveText("bonjour");
  await send(page, "un qcm");
  await expect(block(page, "ask")).toContainText("En attente de votre réponse");
  const qcm = page.frameLocator('iframe[title="QCM : ask"]');
  await expect(qcm.getByRole("button", { name: "Répondre" })).toBeVisible();
  await expect(qcm.locator("html")).toHaveAttribute("data-theme", "dark");
  await expectAccessible(page, "workspace, thème sombre");

  // Back to light: the frame follows without loading again.
  await page.getByRole("button", { name: "Passer au thème clair" }).click();
  await expect(root).toHaveAttribute("data-theme", "light");
  await expect(qcm.locator("html")).toHaveAttribute("data-theme", "light");
});
