// Tests of design_screenshot and design_pdf, over a fake SDK.
// Run with: node --test extensions/tests/
import { test } from "node:test";
import assert from "node:assert/strict";
import { pdfPath, print, screenshot, shotPath } from "../design/shoot.js";

function fakeLightness({ refuse } = {}) {
  const log = [];
  return {
    log,
    files: {
      async readBytes(path) {
        log.push(`read ${path}`);
        return new Uint8Array([1, 2, 3]);
      },
      async writeBytes(path, bytes) {
        log.push(`write ${path} ${bytes.length}`);
      },
    },
    render: {
      async screenshot(path, output, options) {
        if (refuse) throw Object.assign(new Error("refused"), { code: refuse });
        log.push(`screenshot ${path} ${output} ${JSON.stringify(options)}`);
        return { path: output, size: 10 };
      },
      async pdf(path, output, options) {
        if (refuse) throw Object.assign(new Error("refused"), { code: refuse });
        log.push(`pdf ${path} ${output} ${JSON.stringify(options)}`);
        return { path: output, size: 4096 };
      },
    },
  };
}

const draw = async (bytes, page, width) => ({ png: new Uint8Array(5), width, height: 1000, pages: 3 });

test("a page is captured by the server, and the picture goes back to the agent", async () => {
  const l = fakeLightness();
  const out = await screenshot(l, { path: "site/index.html" }, draw);
  assert.deepEqual(out.images, [".design/screenshots/site--index.html.png"]);
  assert.match(out.content, /window of 1280×800 pixels/);
  assert.deepEqual(l.log, ['screenshot site/index.html .design/screenshots/site--index.html.png {"width":1280,"height":800,"full_page":false}']);

  const phone = await screenshot(l, { path: "logo.svg", width: 390, full_page: true, output: "shots/logo.png" }, draw);
  assert.deepEqual(phone.images, ["shots/logo.png"]);
  assert.match(phone.content, /whole page, 390 pixels wide/);
});

test("a page of a PDF is drawn in the frame", async () => {
  const l = fakeLightness();
  const out = await screenshot(l, { path: "rapport.pdf", page: 2, width: 800 }, draw);
  assert.deepEqual(out.images, [shotPath("rapport.pdf", 2)]);
  assert.equal(out.content, "Page 2 of 3 of rapport.pdf, 800×1000 pixels, written to .design/screenshots/rapport.pdf-p2.png.");
  assert.deepEqual(l.log, ["read rapport.pdf", "write .design/screenshots/rapport.pdf-p2.png 5"]);
});

test("what cannot be captured is refused with a reason", async () => {
  const l = fakeLightness();
  for (const args of [
    { path: "notes.txt" },
    { path: "index.html", page: 2 },
    { path: "index.html", output: "shot.jpg" },
  ]) {
    assert.equal((await screenshot(l, args, draw)).status, "error", JSON.stringify(args));
  }
  await assert.rejects(screenshot(l, { path: "../x.html" }, draw), /relative/);
  await assert.rejects(screenshot(l, { path: "index.html", width: 10 }, draw), /width/);
  await assert.rejects(screenshot(l, {}, draw), /path is required/);
  assert.deepEqual(l.log, []);
});

test("a refusal of the host is explained", async () => {
  const out = await screenshot(fakeLightness({ refuse: "render_unavailable" }), { path: "index.html" }, draw);
  assert.equal(out.status, "error");
  assert.match(out.content, /no rendering service/);

  const missing = await print(fakeLightness({ refuse: "not_published" }), { path: "index.html" });
  assert.match(missing.content, /not among the saved files/);
});

test("a page is printed to PDF", async () => {
  const l = fakeLightness();
  const out = await print(l, { path: "rapport.html", paper: "A4", landscape: true });
  assert.match(out.content, /rapport\.html printed to rapport\.pdf \(4 KiB, A4 landscape\)/);
  assert.equal(out.images, undefined);
  assert.deepEqual(l.log, ['pdf rapport.html rapport.pdf {"paper":"A4","landscape":true}']);

  assert.equal(pdfPath("docs/cv.htm"), "docs/cv.pdf");
  assert.equal((await print(l, { path: "rapport.pdf" })).status, "error");
  assert.equal((await print(l, { path: "rapport.html", paper: "B5" })).status, "error");
  assert.equal((await print(l, { path: "rapport.html", output: "x.png" })).status, "error");
});
