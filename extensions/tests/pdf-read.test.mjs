// pdf_read on PDFs written here, with the Node build of pdf.js the pdf
// extension bundles.
import { test } from "node:test";
import assert from "node:assert/strict";
import * as pdfjs from "../../web/node_modules/pdfjs-dist/legacy/build/pdf.mjs";
import { MAX_TEXT, parsePages, ranges, readPdf } from "../pdf/read.js";

/** A PDF of one page per content stream, with Helvetica as F1. */
function pdf(streams) {
  const objects = ["<</Type/Catalog/Pages 2 0 R>>", `<</Type/Pages/Kids[${streams.map((_, i) => `${3 + 2 * i} 0 R`).join(" ")}]/Count ${streams.length}>>`];
  const font = 3 + 2 * streams.length;
  streams.forEach((stream, i) => {
    objects.push(`<</Type/Page/Parent 2 0 R/MediaBox[0 0 300 200]/Contents ${4 + 2 * i} 0 R/Resources<</Font<</F1 ${font} 0 R>>>>>>`);
    objects.push(`<</Length ${stream.length}>>stream\n${stream}\nendstream`);
  });
  objects.push("<</Type/Font/Subtype/Type1/BaseFont/Helvetica>>");
  let out = "%PDF-1.4\n";
  const offsets = [];
  objects.forEach((body, i) => {
    offsets.push(out.length);
    out += `${i + 1} 0 obj${body}endobj\n`;
  });
  const xref = out.length;
  out += `xref\n0 ${objects.length + 1}\n0000000000 65535 f \n${offsets.map((o) => `${String(o).padStart(10, "0")} 00000 n \n`).join("")}`;
  out += `trailer<</Size ${objects.length + 1}/Root 1 0 R>>\nstartxref\n${xref}\n%%EOF\n`;
  return new Uint8Array(Buffer.from(out, "latin1"));
}

const text = (s, y = 150) => `BT /F1 12 Tf 20 ${y} Td (${s}) Tj ET`;
const options = { verbosity: 0, disableFontFace: true, useSystemFonts: false };

test("page ranges", () => {
  assert.deepEqual(parsePages("", 3), [1, 2, 3]);
  assert.deepEqual(parsePages("3, 1-2, 2", 5), [3, 1, 2]);
  assert.deepEqual(parsePages("4-", 6), [4, 5, 6]);
  assert.deepEqual(parsePages("2-9", 3), [2, 3]);
  for (const bad of ["0", "a", "3-1", "7"]) assert.throws(() => parsePages(bad, 5), /pages/);
  assert.equal(ranges([5, 1, 2, 3, 7, 8]), "1-3,5,7-8");
});

test("the text of the pages, then the colours most used first", async () => {
  const data = pdf([
    `0.9 0.2 0.1 rg 10 10 50 50 re f 10 70 50 50 re f ${text("Charte graphique")} ${text("Couleurs", 120)}`,
    `0 0 1 0 k 10 10 50 50 re f 0.9 0.2 0.1 rg 70 10 50 50 re f 0 0 1 RG 0 0 m 100 100 l S`,
  ]);
  const out = await readPdf(pdfjs, data, { path: "charte.pdf" }, options);
  assert.match(out, /^charte\.pdf: 2 page\(s\)\./);
  assert.match(out, /## Page 1\n\nCharte graphique\nCouleurs/);
  assert.match(out, /## Page 2\n\n\(no text: the page is drawn or is an image\)/);
  // The red of both pages first, then the CMYK yellow and the blue stroke.
  assert.match(out, /## Colours[\s\S]*- #e6331a rgb\(230, 51, 26\): 2 use\(s\), page\(s\) 1-2\n- #/);
  assert.match(out, /- #ffeb3d rgb\(255, 235, 61\): 1 use\(s\), page\(s\) 2/);
  assert.match(out, /- #0000ff rgb\(0, 0, 255\): 1 use\(s\), page\(s\) 2/);
});

test("a call reads the pages asked for, and says what is left", async () => {
  // A third of what an answer holds on each page, in lines that fit the page.
  const lines = (n) => Array.from({ length: Math.ceil(MAX_TEXT / 3 / 40) }, (_, i) => text(`${n} ${"x".repeat(38)}`, 190 - (i % 180))).join(" ");
  const pages = Array.from({ length: 4 }, (_, i) => lines(i + 1));
  const data = pdf(pages);
  const out = await readPdf(pdfjs, data, { pages: "2-", colors: false }, options);
  assert.doesNotMatch(out, /## Page 1/);
  assert.match(out, /## Page 2/);
  assert.match(out, /## Page 3/);
  assert.doesNotMatch(out, /## Page 4/);
  assert.match(out, /Stopped before page 4: the answer holds 80 kB of text\. Call pdf_read again with pages "4"\./);
  assert.doesNotMatch(out, /## Colours/);

  // One page past the bound alone, in accented text: its start, in bytes of UTF-8.
  const heavy = Array.from({ length: Math.ceil(MAX_TEXT / 30) }, (_, i) => text(`\\351t\\351 ${"\\351".repeat(36)}`, 190 - (i % 180))).join(" ");
  const one = await readPdf(pdfjs, pdf([heavy]), { colors: false }, options);
  assert.match(one, /\(page 1 is cut here: its text passes what one answer holds, the rest of it cannot be read\)$/);
  assert.ok(new TextEncoder().encode(one).length < MAX_TEXT + 500, `the answer holds ${new TextEncoder().encode(one).length} bytes`);

  // Past half of the time of a call, the text stops too.
  let clock = 0;
  const slow = await readPdf(pdfjs, pdf([text("a"), text("b"), text("c")]), { now: () => (clock += 4000), budget: 20_000 }, options);
  assert.match(slow, /Stopped before page \d: reading took too long\. Call pdf_read again with pages "\d(-3)?"\./);
});

test("a file that is not a PDF is refused", async () => {
  await assert.rejects(readPdf(pdfjs, new Uint8Array(Buffer.from("hello")), {}, options), (err) => err.name === "InvalidPDFException");
});
