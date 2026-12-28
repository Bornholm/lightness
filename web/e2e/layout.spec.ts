// The layout of every page, on a phone and on a wide screen, with the long
// names real workspaces have: nothing makes a page scroll sideways, no word
// of a navigation is cut, and a finger has 44 px to land on.
// Each page passes axe on the way.

import AxeBuilder from "@axe-core/playwright";
import { expect, test, type Page } from "@playwright/test";
import { base, createWorkspace, fileRow, openCreation, send, session, signIn, signInNextAs } from "./helpers";

const NAME = "Réponse à l'appel d'offres du conseil régional 2027";
const FILE = "documents/Compte rendu de la réunion de lancement du projet.md";

type Defect = "déborde" | "mot coupé" | "cible" | "colonne muette";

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
    const width = touch ? screen.width : document.documentElement.clientWidth;
    if (document.documentElement.scrollWidth > width) add("déborde", `page ${document.documentElement.scrollWidth} > ${width}`);
    // A table that scrolls in its box hides its last columns.
    for (const el of document.querySelectorAll("body *")) {
      if (!shown(el) || el.matches("pre, code, input, textarea, .file-tabs, .tabs, .chips")) continue;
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
    // A row that became an item of a list: past its title, a cell says its
    // column, whose head is gone.
    for (const table of document.querySelectorAll<HTMLTableElement>("table")) {
      if (getComputedStyle(table).display !== "block") continue;
      const heads = [...(table.tHead?.rows[0]?.cells ?? [])].map((th) => th.textContent!.trim());
      for (const row of table.tBodies[0]?.rows ?? []) {
        if (row.cells.length !== heads.length) continue;
        [...row.cells].forEach((cell, i) => {
          if (i > 0 && heads[i] && cell.textContent!.trim() && !cell.dataset.label && !cell.querySelector("button, a")) add("colonne muette", heads[i]!);
        });
      }
    }
    if (touch) {
      for (const el of document.querySelectorAll("a, button, summary, select, input, textarea")) {
        // A link inside a sentence follows its line; a control inside its
        // label is reached through the label.
        if (!shown(el) || el.closest("p, .hint, .md, .skip, .stretch")) continue;
        const target = el.closest("label") ?? el;
        const rect = target.getBoundingClientRect();
        if (rect.height < 43.5 || (el.matches("button, a, select, summary") && rect.width < 43.5)) add("cible", `${name(target)} ${Math.round(rect.width)}x${Math.round(rect.height)}`);
      }
    }
    return found;
  }, touch);
}

for (const mode of ["mobile", "desktop"] as const) {
  test.describe(mode, () => {
    test.use(mode === "mobile" ? { viewport: { width: 390, height: 844 }, screen: { width: 390, height: 844 }, hasTouch: true, isMobile: true, colorScheme: "dark" } : { viewport: { width: 1440, height: 900 }, screen: { width: 1440, height: 900 }, colorScheme: "light" });

    const wrong: string[] = [];
    const check = async (page: Page, name: string) => {
      const found = await defects(page, mode === "mobile");
      for (const [kind, what] of Object.entries(found)) wrong.push(`${name}, ${kind}: ${what!.join(" ; ")}`);
      // axe too, in the dark theme on the phone and the light one on the wide
      // screen: each page is read in both.
      // The whole page at once: the bars that stay on screen would cover what
      // is under them.
      const viewport = page.viewportSize()!;
      const height = await page.evaluate(() => document.documentElement.scrollHeight);
      if (height > viewport.height) await page.setViewportSize({ width: viewport.width, height });
      const { violations } = await new AxeBuilder({ page }).withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"]).analyze();
      for (const v of violations) if (v.impact === "serious" || v.impact === "critical") wrong.push(`${name}, axe ${v.id}: ${v.nodes.map((n) => JSON.stringify(n.target)).join(" ; ")}`);
      if (height > viewport.height) await page.setViewportSize(viewport);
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
      await openCreation(page);
      await check(page, "création");
      await page.goto(`${base()}/w/${id}/settings`);
      await check(page, "/w/settings");
      for (const path of ["/storages", "/read-locations", "/connections", "/shares", "/account"]) {
        await page.goto(base() + path);
        await check(page, path);
      }

      await page.context().clearCookies();
      await signInNextAs(page, "root@exemple.fr");
      try {
        await signIn(page);
      } finally {
        await signInNextAs(page);
      }
      // Every page the administration links to, and the ones those link to,
      // but the filters and the entries of a page already seen.
      const seen = new Set<string>();
      const waiting = ["/admin"];
      while (waiting.length) {
        const path = waiting.shift()!;
        if (seen.has(path)) continue;
        seen.add(path);
        expect((await page.goto(base() + path))?.status(), path).toBe(200);
        await check(page, path);
        waiting.push(...(await page.evaluate(() => [...document.querySelectorAll<HTMLAnchorElement>('a[href^="/admin"]:not([download])')].map((a) => a.getAttribute("href")!.split("#")[0]!).filter((href) => !href.includes("?")))));
      }
      expect([...seen]).toEqual(expect.arrayContaining(["/admin/policies/instance", "/admin/policies/role/admin", "/admin/objects/library/collection/edit", "/admin/users"]));
      expect(wrong).toEqual([]);
    });

    test("the workspace", async ({ page }) => {
      test.setTimeout(120_000);
      await signIn(page);
      const id = await createWorkspace(page, { name: NAME });
      const done = () => expect.poll(async () => (await session(page, id)).turn?.status).toBe("done");
      const view = async (name: string) => {
        // The tabs of the narrow view, the buttons of the wide one: a click
        // on a part already shown would hide it.
        const tab = page.getByRole("tab", { name });
        if (mode === "mobile") return tab.click();
        const button = page.getByRole("navigation", { name: "Vues du workspace" }).getByRole("button", { name });
        if ((await button.getAttribute("aria-pressed")) === "false") await button.click();
        await expect(button).toHaveAttribute("aria-pressed", "true");
      };
      await view("Conversation");
      await check(page, "conversation vide");
      await send(page, `écris ${FILE}: # Compte rendu\n\n| Lot | Montant | Responsable |\n|---|---|---|\n| Hébergement | 12 400 € | Équipe infrastructure |\n`);
      await done();
      await send(page, "enchaîne: ls -l documents ; cat absent.md");
      await expect(page.locator(".tool-status", { hasText: /échec|erreur/i }).or(page.locator(".tool-error")).first()).toBeVisible();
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
      const address = async (body: object) => {
        const csrf = (await page.locator("#app").getAttribute("data-csrf"))!;
        const made = await page.request.post(`${base()}/api/workspaces/${id}/shares`, { data: body, headers: { "X-CSRF-Token": csrf } });
        expect(made.status()).toBe(201);
        return new URL((await made.json()).url).pathname;
      };
      const talk = await address({ kind: "conversation", title: NAME, days: 1 });
      const file = await address({ kind: "file", path: FILE, days: 1 });
      if (mode === "mobile") {
        await page.getByRole("button", { name: "Menu du workspace" }).click();
        await page.getByRole("button", { name: "Partager la conversation" }).click();
      } else await page.getByRole("button", { name: "Partager la conversation" }).click();
      await expect(page.getByLabel("Durée")).toBeVisible();
      await check(page, "partage");
      for (const path of [talk, file, "/shares"]) {
        await page.goto(base() + path);
        await expect(page.locator(".md, [data-share]").first()).toBeVisible();
        await check(page, path === "/shares" ? path : "page publique");
      }
      expect(wrong).toEqual([]);
    });
  });
}
