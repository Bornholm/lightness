// A large file goes up with XMLHttpRequest, which reports its progress:
// the bytes must still reach the server whole, with the CSRF token.

import { expect, test } from "@playwright/test";
import { createWorkspace, fileRow, publishedBytes, saveStatus, signIn } from "./helpers";

test("a large file a person adds is uploaded whole, its progress shown on the way", async ({ page, browserName }) => {
  // The slow link is emulated through CDP, which only Chromium speaks.
  test.skip(browserName !== "chromium", "needs CDP");
  test.setTimeout(60_000);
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
    const scope = window as unknown as { recordSave: (t: string) => void; stopRecording: () => void };
    const observer = new MutationObserver(() => scope.recordSave(status.textContent ?? ""));
    observer.observe(status, { subtree: true, childList: true, characterData: true });
    scope.stopRecording = () => observer.disconnect();
  });

  // A slow link, so the progress has time to show: 600 KiB at 200 KiB/s.
  const cdp = await page.context().newCDPSession(page);
  await cdp.send("Network.emulateNetworkConditions", { offline: false, latency: 0, downloadThroughput: -1, uploadThroughput: 200 << 10 });

  await page.locator('input[type="file"]').setInputFiles([{ name: "grand.bin", mimeType: "application/octet-stream", buffer: large }]);
  await expect(fileRow(page, "grand.bin")).toBeVisible();
  await expect.poll(async () => (await publishedBytes(page, id, "grand.bin"))?.equals(large) ?? false).toBe(true);
  await expect(saveStatus(page)).toHaveText(/Enregistré/);

  await page.evaluate(() => (window as unknown as { stopRecording: () => void }).stopRecording());
  const progress = labels.filter((l) => l.startsWith("Envoi"));
  expect(progress.length).toBeGreaterThan(0);
  for (const label of progress) expect(label).toMatch(/^Envoi de grand\.bin : \d+ % \(/);
  expect(errors).toEqual([]);
});
