import { expect, test } from "@playwright/test";
import { createWorkspace, fileRow, openTerminal, saveStatus, send, signIn } from "./helpers";

const GUIDE = [
  "---",
  "name: Guide",
  "---",
  "",
  "# Guide",
  "",
  "[Haut](#guide), [la suite](#cest-parti-), [la racine](/autre.md), [la fin](/autre.md#fin) et [un dossier](img/).",
  "",
  "## C'est parti !",
  "",
  "| Page | Contenu |",
  "|---|:-:|",
  "| 1 | Couverture |",
  "| 2 | Colophon |",
  "",
  "- [x] fait",
  "- [ ] à faire",
  "",
  "~~ancien~~ et <b>pas du HTML</b>, une note[^1], la même[^1].",
  "",
  "![Carré](img/carre.svg) [Autre page](../autre.md)",
  "",
  "[^1]: La note, et la suivante[^2].",
  "[^2]: La note de la note.",
].join("\n");

// Markdown, in the explorer and in the chat: the tables and the rest of
// GitHub's syntax, the images of the workspace, the links to its files.
test("markdown: tables, task lists, workspace images and links, in a file and in the chat", async ({ page }) => {
  const errors: string[] = [];
  page.on("pageerror", (err) => errors.push(err.message));
  await signIn(page);
  await createWorkspace(page, { name: `Markdown ${Date.now()}` });

  await openTerminal(page);
  const command = page.getByRole("textbox", { name: /Commande/ });
  const svg = '<svg xmlns="http://www.w3.org/2000/svg" width="40" height="20"><rect width="40" height="20" fill="teal"/></svg>';
  await command.fill(
    `mkdir -p docs/img && printf '${GUIDE.replace(/'/g, "'\\''").replace(/\n/g, "\\n")}' > docs/guide.md && printf '%s' '${svg}' > docs/img/carre.svg && printf '# Autre\\n\\n${"Ligne.\\n\\n".repeat(80)}## Fin\\n\\nLa fin.\\n' > autre.md && echo fait`,
  );
  await command.press("Enter");
  await expect(page.getByRole("log", { name: "Sortie du terminal" })).toContainText("fait");
  await expect(saveStatus(page)).toHaveText(/Enregistré/);

  await page.getByRole("button", { name: "Dossier docs", exact: true }).click();
  await fileRow(page, "docs/guide.md").click();

  const editor = page.getByRole("region", { name: "Édition de docs/guide.md" });
  const preview = editor.locator(".editor-preview");
  await expect(editor.getByRole("button", { name: "Aperçu" })).toHaveAttribute("aria-pressed", "true");

  const table = preview.getByRole("table");
  await expect(table.getByRole("columnheader", { name: "Contenu" })).toBeVisible();
  await expect(table.getByRole("cell", { name: "Couverture" })).toHaveCSS("text-align", "center");
  await expect(preview.getByRole("checkbox", { name: "Fait" })).toBeChecked();
  await expect(preview.locator("del")).toHaveText("ancien");
  await expect(preview).toContainText("<b>pas du HTML</b>");
  await expect(preview.locator("b")).toHaveCount(0);
  const notes = preview.getByRole("region", { name: "Notes" });
  await expect(notes.getByRole("listitem")).toHaveText([/La note, et la suivante/, /La note de la note/]);
  const anchors = await preview.locator("[id]").evaluateAll((els) => els.map((el) => el.id));
  expect(new Set(anchors).size).toBe(anchors.length);
  await expect(preview.locator(".md-frontmatter")).toContainText("name: Guide");

  const image = preview.getByRole("img", { name: "Carré" });
  await expect(image).toBeVisible();
  expect(await image.evaluate((img: HTMLImageElement) => img.naturalWidth)).toBe(40);

  // The source is one click away, with the focus, and comes back as it was.
  await editor.getByRole("button", { name: "Source" }).click();
  const source = editor.getByRole("textbox", { name: "Contenu de docs/guide.md" });
  await expect(source).toHaveValue(GUIDE);
  await expect(source).toBeFocused();

  // A change made in the source is saved from the preview, Ctrl+S included.
  await source.press("Control+End");
  await source.pressSequentially("\n\nAjout.");
  await editor.getByRole("button", { name: "Aperçu" }).click();
  await expect(preview.getByRole("paragraph").filter({ hasText: "Ajout." })).toBeVisible();
  await expect(editor.getByRole("button", { name: "Enregistrer", exact: true })).toBeEnabled();
  await page.keyboard.press("Control+s");
  await expect(editor.getByRole("button", { name: "Enregistrer", exact: true })).toHaveCount(0);
  await expect(saveStatus(page)).toHaveText(/Enregistré/);

  // The image is read once, not at each change of the page nor at each
  // switch to the source and back.
  const src = await image.getAttribute("src");
  await editor.getByRole("button", { name: "Source" }).click();
  await editor.getByRole("button", { name: "Aperçu" }).click();
  expect(await image.getAttribute("src")).toBe(src);

  // A link to a heading reaches its anchor; an absolute link starts from the
  // root of the workspace.
  const heading = preview.getByRole("heading", { name: "Guide" });
  const anchor = await heading.getAttribute("id");
  expect(await preview.getByRole("link", { name: "Haut" }).getAttribute("href")).toBe(`#${anchor}`);
  const next = await preview.getByRole("heading", { name: "C'est parti !" }).getAttribute("id");
  expect(await preview.getByRole("link", { name: "la suite" }).getAttribute("href")).toBe(`#${next}`);
  await expect(preview.getByRole("button", { name: "la racine" })).toHaveAttribute("title", "Ouvrir autre.md");
  // A folder is no file to open.
  await expect(preview.getByRole("button", { name: "un dossier" })).toHaveCount(0);
  await expect(preview.getByText("un dossier")).toBeVisible();
  // Heading and note anchors never meet.
  const ids = await preview.locator("[id]").evaluateAll((els) => els.map((el) => el.id));
  expect(new Set(ids).size).toBe(ids.length);

  // A link to a file of the workspace opens it, at the heading it names.
  await preview.getByRole("button", { name: "la fin" }).click();
  const other = page.getByRole("region", { name: "Édition de autre.md" });
  await expect(other).toBeVisible();
  await expect(other.getByRole("heading", { name: "Fin" })).toBeInViewport();
  await expect(other.locator(".editor-preview")).toBeFocused();

  // The same Markdown in an answer of the agent.
  await send(page, "lis docs/guide.md");
  const answer = page.locator(".msg-assistant").last();
  await expect(answer.getByRole("table").getByRole("cell", { name: "Colophon" })).toBeVisible();
  await expect(answer.getByRole("img", { name: "Carré" })).toHaveCount(0);
  await fileRow(page, "docs/guide.md").click();
  expect(await image.getAttribute("src")).toBe(src);

  expect(errors).toEqual([]);
});
