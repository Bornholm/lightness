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
  const toggle = page.getByRole("button", { name: "Afficher les fichiers cachés" });

  await expect(fileRow(page, "LISEZMOI.md")).toBeVisible();
  await expect(folder("docs")).toHaveAttribute("aria-expanded", "false");
  await expect(folder("docs/sub")).toHaveCount(0);
  await expect(folder(".cache")).toHaveCount(0);
  await expect(toggle).toHaveAttribute("aria-pressed", "false");

  await folder("docs").click();
  await expect(folder("docs")).toHaveAttribute("aria-expanded", "true");
  await folder("docs/sub").click();
  await expect(fileRow(page, "docs/sub/a.md")).toBeVisible();

  await toggle.click();
  await expect(toggle).toHaveAttribute("aria-pressed", "true");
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
  await page.locator(".files").screenshot({ path: "/tmp/claude-1000/s/057006920943/scratchpad/explorer.png" });

  expect(errors).toEqual([]);
});
