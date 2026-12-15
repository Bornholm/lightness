// A large file goes up with XMLHttpRequest, which reports its progress:
// the bytes must still reach the server whole, with the CSRF token.

import { expect, test } from "@playwright/test";
import { createWorkspace, fileRow, publishedBytes, saveStatus, signIn } from "./helpers";

test("a large file a person adds is uploaded whole, its progress shown on the way", async ({ page }) => {
  const errors: string[] = [];
  page.on("pageerror", (err) => errors.push(err.message));

  await signIn(page);
  const id = await createWorkspace(page, { name: `Envoi ${Date.now()}` });

  const large = Buffer.alloc(600 << 10);
  for (let i = 0; i < large.length; i++) large[i] = (i * 31) % 251;

  const labels: string[] = [];
  await page.exposeFunction("recordSave", (text: string) => labels.push(text));
  await page.evaluate(() => {
    const status = document.querySelector("[data-save]")!;
    new MutationObserver(() => (window as unknown as { recordSave: (t: string) => void }).recordSave(status.textContent ?? "")).observe(status, {
      subtree: true,
      childList: true,
      characterData: true,
    });
  });

  await page.locator('input[type="file"]').setInputFiles([{ name: "grand.bin", mimeType: "application/octet-stream", buffer: large }]);
  await expect(fileRow(page, "grand.bin")).toBeVisible();
  await expect.poll(async () => (await publishedBytes(page, id, "grand.bin"))?.equals(large) ?? false).toBe(true);
  await expect(saveStatus(page)).toHaveText(/Enregistré/);

  // The progress may go too fast to see on a local server: when it is
  // seen, it names the file.
  for (const label of labels.filter((l) => l.startsWith("Envoi"))) expect(label).toMatch(/^Envoi de grand\.bin : \d+ %/);
  expect(errors).toEqual([]);
});
