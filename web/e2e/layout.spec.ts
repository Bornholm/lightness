// The layout of every page, on a phone and on a wide screen, with the long
// names real workspaces have: nothing makes a page scroll sideways, no word
// of a navigation is cut, and a finger has 44 px to land on.
//
// PENDING lists what the redesign (phase 19 of PLAN.md) has yet to fix. The
// test also fails when a listed defect is gone: the list only gets shorter.

import { expect, test, type Page } from "@playwright/test";
import { base, createWorkspace, fileRow, send, session, signIn, signInNextAs } from "./helpers";

const NAME = "Réponse à l'appel d'offres du conseil régional 2027";
const FILE = "documents/Compte rendu de la réunion de lancement du projet.md";

type Defect = "déborde" | "mot coupé" | "cible";
const PENDING: Record<"mobile" | "desktop", Record<string, Defect[]>> = {
  mobile: {
    "/": ["cible"],
    "/w/settings": ["déborde", "cible"],
    "/storages": ["mot coupé", "cible"],
    "/connections": ["cible"],
    "/admin": ["déborde", "mot coupé", "cible"],
    "/admin/affiliations": ["déborde", "mot coupé", "cible"],
    "/admin/audit": ["déborde", "mot coupé", "cible"],
    "/admin/collections": ["déborde", "mot coupé", "cible"],
    "/admin/commands": ["déborde", "mot coupé", "cible"],
    "/admin/definitions": ["déborde", "mot coupé", "cible"],
    "/admin/extensions": ["déborde", "mot coupé", "cible"],
    "/admin/llm": ["déborde", "mot coupé", "cible"],
    "/admin/mcp": ["déborde", "mot coupé", "cible"],
    "/admin/modules": ["déborde", "mot coupé", "cible"],
    "/admin/objects/inventory/inventory": ["déborde", "mot coupé", "cible"],
    "/admin/objects/library/collection": ["déborde", "mot coupé", "cible"],
    "/admin/policies": ["déborde", "mot coupé", "cible"],
    "/admin/policies/instance": ["déborde", "mot coupé", "cible"],
    "/admin/read-locations": ["déborde", "mot coupé", "cible"],
    "/admin/skills": ["déborde", "mot coupé", "cible"],
    "/admin/storages": ["déborde", "mot coupé", "cible"],
    "/admin/templates": ["déborde", "mot coupé", "cible"],
    "/admin/tools": ["déborde", "mot coupé", "cible"],
    "/admin/users": ["déborde", "mot coupé", "cible"],
    "conversation vide": ["cible"],
    "conversation": ["cible"],
    "fichiers": ["cible"],
    "document": ["cible"],
    "terminal": ["cible"],
    "extensions": ["cible"],
  },
  desktop: {
    "/admin/users": ["déborde"],
  },
};

/** What is wrong with the page as it stands, by kind of defect. */
async function defects(page: Page, touch: boolean): Promise<Partial<Record<Defect, string[]>>> {
  return page.evaluate((touch) => {
    const found: Record<string, string[]> = {};
    const add = (kind: string, what: string) => {
      const list = (found[kind] ??= []);
      if (list.length < 6 && !list.includes(what)) list.push(what);
    };
    const name = (el: Element) => `${el.tagName.toLowerCase()}.${[...el.classList].join(".")} « ${(el.getAttribute("aria-label") ?? el.textContent ?? "").trim().slice(0, 40)} »`;
    const shown = (el: Element) => {
      const rect = el.getBoundingClientRect();
      return rect.width > 1 && rect.height > 1 && getComputedStyle(el).visibility !== "hidden";
    };
    // The visual viewport of a phone grows with the page: its own width is
    // the one of the screen.
    if (document.documentElement.scrollWidth > screen.width) add("déborde", `page ${document.documentElement.scrollWidth} > ${screen.width}`);
    // A table that scrolls in its box hides its last columns.
    for (const el of document.querySelectorAll("main *")) {
      if (!shown(el) || el.matches("pre, code, input, textarea, .tabs")) continue;
      if (/(auto|scroll)/.test(getComputedStyle(el).overflowX) && el.scrollWidth > el.clientWidth + 1) add("déborde", `${name(el)} ${el.scrollWidth} > ${el.clientWidth}`);
    }
    // A word laid out on two lines has two boxes.
    for (const el of document.querySelectorAll("nav a, nav button, [role=tab], .btn")) {
      if (!shown(el)) continue;
      const walker = document.createTreeWalker(el, NodeFilter.SHOW_TEXT);
      for (let node = walker.nextNode(); node; node = walker.nextNode()) {
        for (const word of node.textContent!.matchAll(/\S+/g)) {
          const range = document.createRange();
          range.setStart(node, word.index);
          range.setEnd(node, word.index + word[0].length);
          const lines = new Set([...range.getClientRects()].filter((r) => r.width > 1).map((r) => Math.round(r.top)));
          if (lines.size > 1) add("mot coupé", name(el));
        }
      }
    }
    if (touch) {
      for (const el of document.querySelectorAll("a, button, summary, select, input, textarea")) {
        // A link inside a sentence follows its line; a control inside its
        // label is reached through the label.
        if (!shown(el) || el.closest("p, .hint, .md, .skip, .stretch")) continue;
        const target = el.closest("label") ?? el;
        const rect = target.getBoundingClientRect();
        if (rect.height < 43.5 || (el.matches("button, a") && rect.width < 43.5)) add("cible", `${name(target)} ${Math.round(rect.width)}x${Math.round(rect.height)}`);
      }
    }
    return found;
  }, touch);
}

for (const mode of ["mobile", "desktop"] as const) {
  test.describe(mode, () => {
    test.use(mode === "mobile" ? { viewport: { width: 390, height: 844 }, screen: { width: 390, height: 844 }, hasTouch: true, isMobile: true } : { viewport: { width: 1440, height: 900 }, screen: { width: 1440, height: 900 } });

    const wrong: string[] = [];
    const check = async (page: Page, name: string) => {
      const found = await defects(page, mode === "mobile");
      const pending = PENDING[mode][name] ?? [];
      for (const [kind, what] of Object.entries(found)) if (!pending.includes(kind as Defect)) wrong.push(`${name}, ${kind}: ${what!.join(" ; ")}`);
      for (const kind of pending) if (!(kind in found)) wrong.push(`${name}: « ${kind} » is fixed, take it out of PENDING`);
    };

    test.beforeEach(() => void (wrong.length = 0));

    test("the pages", async ({ page }) => {
      test.setTimeout(120_000);
      await page.goto(base() + "/login");
      await check(page, "/login");
      await signIn(page);
      const id = await createWorkspace(page, { name: NAME });
      await page.goto(base() + "/");
      await check(page, "/");
      await page.goto(`${base()}/w/${id}/settings`);
      await check(page, "/w/settings");
      for (const path of ["/storages", "/connections"]) {
        await page.goto(base() + path);
        await check(page, path);
      }

      await page.context().clearCookies();
      await signInNextAs(page, "root@exemple.fr");
      await signIn(page);
      await signInNextAs(page);
      await page.goto(base() + "/admin");
      // Every page the administration links to, and the ones a role opens.
      const paths = await page.evaluate(() => [...document.querySelectorAll<HTMLAnchorElement>('a[href^="/admin"]')].map((a) => a.getAttribute("href")!));
      expect(paths.length).toBeGreaterThan(10);
      for (const path of [...new Set([...paths, "/admin/policies/instance"])].filter((p) => !p.includes("?")).sort()) {
        expect((await page.goto(base() + path))?.status(), path).toBe(200);
        await check(page, path);
      }
      expect(wrong).toEqual([]);
    });

    test("the workspace", async ({ page }) => {
      await signIn(page);
      const id = await createWorkspace(page, { name: NAME });
      const done = () => expect.poll(async () => (await session(page, id)).turn?.status).toBe("done");
      const view = async (name: string) => {
        const tab = page.getByRole("tab", { name });
        if (await tab.count()) await tab.click();
      };
      await view("Conversation");
      await check(page, "conversation vide");
      await send(page, `écris ${FILE}: # Compte rendu\n\n| Lot | Montant | Responsable |\n|---|---|---|\n| Hébergement | 12 400 € | Équipe infrastructure |\n`);
      await done();
      await send(page, "enchaîne: ls -l documents ; cat absent.md");
      await expect(page.locator(".tool-status", { hasText: /échec|erreur|1/i }).or(page.locator(".tool-error")).first()).toBeVisible();
      await done();
      await check(page, "conversation");
      await view("Fichiers");
      await page.getByRole("button", { name: /documents/ }).first().click();
      await expect(fileRow(page, FILE)).toBeVisible();
      await check(page, "fichiers");
      await fileRow(page, FILE).click();
      await expect(page.locator(".editor-preview, .ws-editor").first()).toBeVisible();
      await check(page, "document");
      await page.reload();
      await expect(page.locator("[data-save]")).toHaveText(/Enregistré/);
      await view("Terminal");
      await check(page, "terminal");
      await view("Extensions");
      await check(page, "extensions");
      expect(wrong).toEqual([]);
    });
  });
}
