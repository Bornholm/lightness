// Screenshots and PDF in the design extension (phase 10). The development
// server stands a fake renderer in for Gotenberg: a white PNG, a PDF of one
// page. A page of a PDF is drawn in the frame of the extension, with pdf.js.
// The fake model calls design_screenshot on "capture de la page" and
// "capture du rapport", and design_pdf on "imprime la page".

import { expect, test } from "@playwright/test";
import { createWorkspace, pdf, publishedBytes, saveStatus, send, session, signIn } from "./helpers";

const PNG = Buffer.from([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a]);

test("design: the agent captures a page and a page of a PDF, and prints a page", async ({ page }) => {
  test.setTimeout(120_000);
  const errors: string[] = [];
  page.on("pageerror", (err) => errors.push(err.message));

  await signIn(page);
  const id = await createWorkspace(page, { name: `Rendu ${Date.now()}` });
  await page.locator('input[type="file"]').setInputFiles([
    { name: "page.html", mimeType: "text/html", buffer: Buffer.from("<!doctype html><h1>Rapport</h1>") },
    { name: "rapport.pdf", mimeType: "application/pdf", buffer: pdf(["Bonjour PDF", "Seconde page"]) },
  ]);
  await expect(saveStatus(page)).toHaveText(/Enregistré/);

  const done = () => expect.poll(async () => (await session(page, id)).turn?.status ?? "done").toBe("done");
  const results = async (tool: string, n: number) => {
    await expect.poll(async () => (await session(page, id)).messages.filter((m: any) => m.role === "tool" && m.tool_name === tool).length, { timeout: 30_000 }).toBe(n);
    return (await session(page, id)).messages.filter((m: any) => m.role === "tool" && m.tool_name === tool)[n - 1];
  };
  const png = async (path: string) => {
    await expect.poll(async () => (await publishedBytes(page, id, path))?.subarray(0, 8).equals(PNG) ?? false, { timeout: 20_000 }).toBe(true);
  };

  // A page: the server renders it, the tab writes the PNG.
  await send(page, "une capture de la page");
  const shot = await results("design_screenshot", 1);
  expect(shot.tool_status ?? "ok").toBe("ok");
  expect(shot.content).toContain("Screenshot of page.html (a window of 1280×800 pixels) written to .design/screenshots/page.html.png.");
  await done();
  await png(".design/screenshots/page.html.png");

  // A page of a PDF: drawn in the frame.
  await send(page, "une capture du rapport");
  const drawn = await results("design_screenshot", 2);
  expect(drawn.tool_status ?? "ok").toBe("ok");
  expect(drawn.content).toMatch(/^Page 1 of 2 of rapport\.pdf, 600×\d+ pixels, written to \.design\/screenshots\/rapport\.pdf-p1\.png\./);
  await done();
  await png(".design/screenshots/rapport.pdf-p1.png");

  // The page printed to PDF, next to it.
  await send(page, "imprime la page");
  const printed = await results("design_pdf", 1);
  expect(printed.tool_status ?? "ok").toBe("ok");
  expect(printed.content).toContain("page.html printed to page.pdf");
  await done();
  await expect.poll(async () => (await publishedBytes(page, id, "page.pdf"))?.subarray(0, 5).toString() ?? "", { timeout: 20_000 }).toBe("%PDF-");

  // A capture taken again replaces the previous one, in this tab and after
  // a reload, when the guard no longer remembers who wrote it.
  await send(page, "une autre capture de la page");
  expect((await results("design_screenshot", 3)).tool_status ?? "ok").toBe("ok");
  await done();
  await page.reload();
  await expect(saveStatus(page)).toHaveText(/Enregistré/);
  await send(page, "encore une capture de la page");
  const again = await results("design_screenshot", 4);
  expect(`${again.tool_status ?? "ok"} ${again.content}`).toMatch(/^ok Screenshot of page\.html/);
  await done();

  expect(errors).toEqual([]);
});
