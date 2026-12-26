import { readFileSync } from "node:fs";
import { expect, test } from "@playwright/test";
import { createWorkspace, fileRow, openTerminal, saveStatus, signIn } from "./helpers";

// The explorer starts folded, without the hidden files: a workspace full of
// folders, .design among them, would fill the column otherwise.
test("folders start folded, hidden files are shown on demand, and the explorer remembers", async ({ page }) => {
  const errors: string[] = [];
  page.on("pageerror", (err) => errors.push(err.message));
  await signIn(page);
  await createWorkspace(page, { name: `Explorateur ${Date.now()}` });

  await openTerminal(page);
  const command = page.getByRole("textbox", { name: /Commande/ });
  await command.fill("mkdir -p docs/sub .cache && echo a > docs/sub/a.md && echo z > .cache/z && echo r > LISEZMOI.md && echo fait");
  await command.press("Enter");
  await expect(page.getByRole("log", { name: "Sortie du terminal" })).toContainText("fait");
  await expect(saveStatus(page)).toHaveText(/Enregistré/);

  const folder = (path: string) => page.getByRole("button", { name: `Dossier ${path}`, exact: true });
  // In the menu of the files, which closes when the choice is made.
  const toggle = page.getByRole("button", { name: "Afficher les fichiers cachés" });
  const more = page.getByRole("button", { name: "Autres actions sur les fichiers" });

  await expect(fileRow(page, "LISEZMOI.md")).toBeVisible();

  // Opened without the focus, as a touch does on Safari, a menu closes when
  // one presses outside of it.
  await more.evaluate((el: HTMLElement) => el.click());
  await expect(more).toHaveAttribute("aria-expanded", "true");
  await page.getByRole("heading", { name: "Fichiers" }).click();
  await expect(more).toHaveAttribute("aria-expanded", "false");
  await expect(folder("docs")).toHaveAttribute("aria-expanded", "false");
  await expect(folder("docs/sub")).toHaveCount(0);
  await expect(folder(".cache")).toHaveCount(0);
  await more.click();
  await expect(toggle).toHaveAttribute("aria-pressed", "false");
  await more.click();

  await folder("docs").click();
  await expect(folder("docs")).toHaveAttribute("aria-expanded", "true");
  await folder("docs/sub").click();
  await expect(fileRow(page, "docs/sub/a.md")).toBeVisible();

  await more.click();
  await toggle.click();
  await more.click();
  await expect(toggle).toHaveAttribute("aria-pressed", "true");
  await more.click();
  await expect(folder(".cache")).toBeVisible();
  await expect(fileRow(page, ".cache/z")).toHaveCount(0);

  // Folding a folder folds what it holds.
  await folder("docs").click();
  await expect(folder("docs/sub")).toHaveCount(0);
  await folder("docs").click();
  await expect(folder("docs/sub")).toHaveAttribute("aria-expanded", "false");

  // The state is the same after a reload.
  await page.reload();
  await expect(saveStatus(page)).toHaveText(/Enregistré/);
  await expect(folder(".cache")).toBeVisible();
  await expect(folder("docs")).toHaveAttribute("aria-expanded", "true");

  // A folder downloads as a zip of what it holds.
  await page.getByRole("button", { name: "Actions sur docs", exact: true }).click();
  const [download] = await Promise.all([page.waitForEvent("download"), page.locator("#menu-docs").getByRole("button", { name: "Télécharger" }).click()]);
  expect(download.suggestedFilename()).toBe("docs.zip");
  const archive = readFileSync(await download.path());
  expect(archive.subarray(0, 2).toString()).toBe("PK");
  expect(archive.includes(Buffer.from("docs/sub/a.md"))).toBe(true);
  expect(archive.includes(Buffer.from("LISEZMOI.md"))).toBe(false);

  // A refusal of the server shows, rather than being saved as a zip.
  await page.route("**/export.zip?path=*", (route) =>
    route.fulfill({ status: 404, contentType: "application/json", body: JSON.stringify({ error: { code: "not_found", message: "Dossier introuvable." } }) }),
  );
  let downloads = 0;
  page.on("download", () => downloads++);
  await page.getByRole("button", { name: "Actions sur docs", exact: true }).click();
  await page.locator("#menu-docs").getByRole("button", { name: "Télécharger" }).click();
  await expect(page.locator(".side-note")).toHaveText("Dossier introuvable.");
  expect(downloads).toBe(0);

  expect(errors).toEqual([]);
});
