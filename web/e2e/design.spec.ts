// The design extension: a collection of the definitions directory holds
// plugins and design systems, the agent searches them and gets a brief
// written under .design/, and a panel chooses the design system of the
// workspace. The fake model calls design_search on "catalogue design" and
// design_use on "brief design".

import { mkdirSync, rmSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import AxeBuilder from "@axe-core/playwright";
import { expect, test } from "@playwright/test";
import { base, conversation, createWorkspace, device, saveStatus, send, session, signIn, signInNextAs } from "./helpers";

const files: Record<string, string> = {
  "dashboard/SKILL.md": "---\nname: dashboard\ndescription: Build a dashboard.\n---\n\nLay out the figures first.\n",
  "dashboard/eskiss.yaml":
    'title: Tableau de bord\nlicense: MIT\nmode: live-artifact\ntags: [data]\ninputs:\n  - name: topic\n    required: true\nbrief: "A dashboard about {{topic}}."\ncraft: [typography]\n',
  "dashboard/references/layout.md": "Use a grid of twelve columns.\n",
  "craft/typography.md": "# Typography\n\nUse one scale.\n",
  "design-systems/maison/DESIGN.md": "# Maison\n\n> Category: Marque\n> La charte de la maison.\n\nBleu nuit et blanc.\n",
  "design-systems/maison/tokens.css": ":root { --bg: #0b1f3a; --ink: #ffffff; --accent: #ff7a00; }\n",
  "design-systems/atelier/DESIGN.md": "# Atelier\n\n> Category: Produit\n> Sobre et dense.\n",
};

test("design: the agent searches a collection and gets a brief, the panel chooses the design system", async ({ page, browser }) => {
  test.setTimeout(120_000);
  const errors: string[] = [];
  page.on("pageerror", (err) => errors.push(err.message));

  const definitions = process.env.E2E_DEFINITIONS_DIR;
  if (!definitions) throw new Error("E2E_DEFINITIONS_DIR is not set: the global setup did not start the server");
  const collections = join(definitions, "collections");

  for (const [path, content] of Object.entries(files)) {
    mkdirSync(dirname(join(collections, "atelier", path)), { recursive: true });
    writeFileSync(join(collections, "atelier", path), content);
  }
  writeFileSync(join(collections, "atelier.yaml"), "name: Atelier de design\ndescription: Méthodes et chartes de la maison.\nkind: design\n");

  // The administrator, on another device, applies the directory and turns the collection on.
  const { context, page: admin } = await device(browser);
  await signInNextAs(admin, "root@exemple.fr");
  await signIn(admin);
  await signInNextAs(admin);

  const sync = async () => {
    await admin.goto(base() + "/admin/definitions");
    await admin.getByRole("button", { name: "Synchroniser maintenant" }).click();
    await expect(admin.getByText("Définitions appliquées.")).toBeVisible();
  };

  try {
    await sync();
    await expect(admin.getByText("collection atelier")).toBeVisible();
    await admin.goto(base() + "/admin/collections");
    await expect(admin.getByText("Méthodes et chartes de la maison.")).toBeVisible();
    await admin.getByRole("button", { name: "Activer Atelier de design" }).click();
    await expect(admin.getByText("« atelier » est activé.")).toBeVisible();

    await signIn(page);
    const id = await createWorkspace(page, { name: `Design ${Date.now()}` });
    const done = () => expect.poll(async () => (await session(page, id)).turn?.status ?? "done").toBe("done");
    const result = async (tool: string) => {
      await expect.poll(async () => (await session(page, id)).messages.filter((m: any) => m.role === "tool" && m.tool_name === tool).length).toBe(1);
      return (await session(page, id)).messages.find((m: any) => m.role === "tool" && m.tool_name === tool);
    };

    // The agent is told of the tools, and finds the plugin.
    await send(page, "contexte");
    await expect(conversation(page)).toContainText("design_search");
    await done();

    await send(page, "le catalogue design, s'il te plaît");
    const found = await result("design_search");
    expect(found.content).toContain("- dashboard [live-artifact] Tableau de bord: Build a dashboard.");
    await done();

    // The panel lists the design systems, and one is chosen for the workspace.
    await page.getByRole("button", { name: "Extensions" }).click();
    const panel = page.frameLocator('iframe[title="Design (Design)"]');
    await expect(panel.getByText("2 design systems, 1 méthode pour l'agent.")).toBeVisible();
    await expect(panel.getByText("La charte de la maison.")).toBeVisible();
    const maison = panel.locator('li[data-system="maison"]');
    await maison.getByRole("button", { name: "Couleurs" }).click();
    await expect(maison.getByRole("list", { name: "Couleurs de Maison" }).getByRole("listitem")).toHaveCount(3);
    await maison.getByRole("button", { name: "Choisir" }).click();
    await expect(panel.getByText("Design system de ce workspace : maison")).toBeVisible();
    await expect(maison.getByRole("button", { name: "Choisi" })).toHaveAttribute("aria-pressed", "true");
    await expect.poll(async () => Object.keys((await session(page, id)).manifest)).toContain(".design/settings.json");

    for (const colorScheme of ["light", "dark"] as const) {
      await page.emulateMedia({ colorScheme });
      const results = await new AxeBuilder({ page }).withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"]).analyze();
      const blocking = results.violations.filter((v) => v.impact === "serious" || v.impact === "critical");
      expect(blocking.map((v) => `${colorScheme} ${v.id}: ${v.nodes.map((n) => JSON.stringify(n.target)).join(" ")}`)).toEqual([]);
    }
    await page.emulateMedia({ colorScheme: "light" });

    // The brief names the files written into the workspace, with the chosen design system.
    await send(page, "le brief design maintenant");
    const brief = await result("design_use");
    expect(brief.tool_status ?? "ok").not.toBe("error");
    expect(brief.content).toContain("# Design brief");
    expect(brief.content).toContain("Design system: maison.");
    expect(brief.content).toContain("Suivi des ventes");
    expect(brief.content).toContain("A dashboard about ventes.");
    expect(brief.content).toContain("Follow `.design/plugin/SKILL.md`");
    expect(brief.content).toContain("`.design/craft/typography.md`");
    await done();

    await expect
      .poll(async () => Object.keys((await session(page, id)).manifest).filter((path) => path.startsWith(".design/") && /\.\w+$/.test(path)).sort(), { timeout: 20_000 })
      .toEqual([
        ".design/BRIEF.md", ".design/craft/typography.md", ".design/design-system/DESIGN.md", ".design/design-system/tokens.css", ".design/manifest.json",
        ".design/plugin/SKILL.md", ".design/plugin/eskiss.yaml", ".design/plugin/references/layout.md", ".design/settings.json",
      ]);
    await expect(saveStatus(page)).toHaveText(/Enregistré/);

    // The agent reads what the brief names.
    await send(page, "lis .design/plugin/SKILL.md");
    await expect(conversation(page)).toContainText("Lay out the figures first.");
    await done();

    // Turned off, the collection is gone for the agent.
    await admin.getByRole("button", { name: "Désactiver Atelier de design" }).click();
    await expect(admin.getByText("« atelier » est désactivé.")).toBeVisible();
    await page.reload();
    await expect(saveStatus(page)).toHaveText(/Enregistré/);
    await send(page, "encore le catalogue design");
    await expect(conversation(page)).toContainText("No design collection is available");
    await done();
  } finally {
    // The definitions are those of every test that follows.
    rmSync(collections, { recursive: true, force: true });
    await sync().catch(() => {});
    await context.close();
  }

  expect(errors).toEqual([]);
});
