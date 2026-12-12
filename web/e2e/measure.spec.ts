// Timings of what a person waits for in the browser: the workspace page
// until it shows its saved state, then until the shell of the Worker has
// answered a first command. It runs with LIGHTNESS_MEASURE=1 and prints
// figures to compare from one change to the next: it asserts nothing.

import { expect, test } from "@playwright/test";
import { createWorkspace, saveStatus, signIn } from "./helpers";

test.skip(!process.env.LIGHTNESS_MEASURE, "set LIGHTNESS_MEASURE=1 to measure");

const median = (values: number[]) => [...values].sort((a, b) => a - b)[Math.floor(values.length / 2)]!;

test("measure: opening a workspace and the first shell command", async ({ page }) => {
  await signIn(page);
  await createWorkspace(page, { name: "Mesures" });

  const opened: number[] = [];
  const answered: number[] = [];

  for (let i = 0; i < 10; i++) {
    const start = Date.now();
    await page.reload();
    await expect(saveStatus(page)).toHaveText(/Enregistré/);
    opened.push(Date.now() - start);

    const command = page.getByRole("textbox", { name: /Commande/ });
    await command.fill(`echo pret-${i}`);
    await command.press("Enter");
    await expect(page.getByRole("log", { name: "Sortie du terminal" })).toContainText(`pret-${i}`);
    answered.push(Date.now() - start);
  }

  console.log(`workspace page shown:            median ${median(opened)} ms, max ${Math.max(...opened)} ms (n=10, reload)`);
  console.log(`first shell command answered:    median ${median(answered)} ms, max ${Math.max(...answered)} ms (n=10, from the reload)`);
});
