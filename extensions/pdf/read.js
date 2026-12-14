// What the agent gets of a PDF with pdf_read: the text of its pages, and the
// colours its vector drawings and its text use. pdf.js is passed in, so that
// the tests run this with the build of Node.

/**
 * What one answer holds of text, in bytes of UTF-8: the server cuts the
 * result of a tool at 96 KiB, and the colours take a few more.
 */
export const MAX_TEXT = 80_000;

const encoder = new TextEncoder();
const bytes = (text) => encoder.encode(text).length;

/** Cuts text to max bytes of UTF-8, on a character. */
function cutBytes(text, max) {
  let out = text.slice(0, max);
  while (bytes(out) > max) out = out.slice(0, Math.floor(out.length * 0.9));
  return out;
}
/** The time a call may take: the host gives up on a tool after 30 seconds. */
export const BUDGET_MS = 20_000;
/** How many colours the answer lists. */
const MAX_COLOURS = 40;

/**
 * Reads "1-3,5" into the numbers of the pages, in the order given, each once.
 * Empty, it is every page.
 */
export function parsePages(spec, count) {
  const all = Array.from({ length: count }, (_, i) => i + 1);
  const text = String(spec ?? "").trim();
  if (text === "") return all;
  const out = [];
  for (const part of text.split(",")) {
    const m = /^\s*(\d+)\s*(?:-\s*(\d*)\s*)?$/.exec(part);
    if (!m) throw new Error(`pages: "${part.trim()}" is not a page or a range such as 2-5`);
    const from = Number(m[1]);
    const to = m[2] === undefined ? from : m[2] === "" ? count : Number(m[2]);
    if (from < 1 || to < from) throw new Error(`pages: "${part.trim()}" is not a range of pages`);
    if (from > count) throw new Error(`pages: the document has ${count} page(s)`);
    for (let n = from; n <= Math.min(to, count); n++) if (!out.includes(n)) out.push(n);
  }
  return out;
}

/** The text of a page, line by line, without the runs of spaces. */
function pageText(content) {
  let text = "";
  for (const item of content.items) {
    if (typeof item.str !== "string") continue;
    text += item.str;
    if (item.hasEOL) text += "\n";
  }
  return text
    .split("\n")
    .map((line) => line.replace(/\s+/g, " ").trim())
    .filter((line, i, lines) => line !== "" || (i > 0 && lines[i - 1] !== ""))
    .join("\n")
    .trim();
}

/**
 * Reads a PDF. opts: pages ("1-3,5"), colors (true by default), path (for
 * the answer). The pages read past the time of a call are named, to ask for
 * them again.
 */
export async function readPdf(pdfjs, data, opts = {}, loadOptions = {}) {
  const now = opts.now ?? (() => Date.now());
  const budget = opts.budget ?? BUDGET_MS;
  const start = now();
  const task = pdfjs.getDocument({ ...loadOptions, data });
  let doc;
  try {
    doc = await task.promise;
  } catch (err) {
    void task.destroy();
    throw err;
  }
  try {
    const wanted = parsePages(opts.pages, doc.numPages);
    const lines = [];
    const info = (await doc.getMetadata().catch(() => null))?.info ?? {};
    const about = [info.Title, info.Author].filter((v) => typeof v === "string" && v.trim() !== "").map((v) => v.trim());
    lines.push(`${opts.path ?? "PDF"}: ${doc.numPages} page(s)${about.length ? `, ${about.join(", ")}` : ""}.`);

    // The text first: it is what a call is for, and it is quick.
    let total = 0;
    let cut = 0;
    let late = 0;
    const read = [];
    for (const n of wanted) {
      if (now() - start > budget / 2) {
        late = n;
        break;
      }
      const page = await doc.getPage(n);
      let text = pageText(await page.getTextContent());
      page.cleanup();
      const size = bytes(text);
      if (total + size > MAX_TEXT && read.length > 0) {
        cut = n;
        break;
      }
      // One page alone past the bound: its start only, and say so.
      if (size > MAX_TEXT) text = `${cutBytes(text, MAX_TEXT)}\n\n(page ${n} is cut here: its text passes what one answer holds, the rest of it cannot be read)`;
      total += Math.min(size, MAX_TEXT);
      read.push(n);
      lines.push("", `## Page ${n}`, "", text === "" ? "(no text: the page is drawn or is an image)" : text);
    }
    const rest = cut || late ? wanted.slice(wanted.indexOf(cut || late)) : [];
    if (rest.length) {
      const why = cut ? `the answer holds ${MAX_TEXT / 1000} kB of text` : "reading took too long";
      lines.push("", `Stopped before page ${rest[0]}: ${why}. Call pdf_read again with pages "${ranges(rest)}".`);
    }

    if (opts.colors !== false && read.length) lines.push("", ...(await colours(pdfjs, doc, read, () => now() - start > budget)));
    return lines.join("\n");
  } finally {
    void task.destroy();
  }
}

/** The colours the pages fill and stroke with, most used first. */
async function colours(pdfjs, doc, pages, late) {
  const fill = pdfjs.OPS.setFillRGBColor;
  const stroke = pdfjs.OPS.setStrokeRGBColor;
  const images = new Set([pdfjs.OPS.paintImageXObject, pdfjs.OPS.paintInlineImageXObject, pdfjs.OPS.paintImageMaskXObject]);
  /** @type {Map<string, {count: number, pages: Set<number>}>} */
  const seen = new Map();
  const imaged = [];
  const done = [];
  for (const n of pages) {
    if (late()) break;
    const page = await doc.getPage(n);
    const ops = await page.getOperatorList();
    page.cleanup();
    let pictures = 0;
    ops.fnArray.forEach((fn, i) => {
      if (images.has(fn)) pictures++;
      if (fn !== fill && fn !== stroke) return;
      const colour = ops.argsArray[i]?.[0];
      if (typeof colour !== "string" || !/^#[0-9a-f]{6}$/i.test(colour)) return;
      const entry = seen.get(colour.toLowerCase()) ?? { count: 0, pages: new Set() };
      entry.count++;
      entry.pages.add(n);
      seen.set(colour.toLowerCase(), entry);
    });
    if (pictures) imaged.push(`${n} (${pictures})`);
    done.push(n);
  }
  const out = ["## Colours"];
  if (done.length === 0) return [...out, "", "Not read: reading the text took the time of the call. Call pdf_read again on fewer pages."];
  const sorted = [...seen.entries()].sort((a, b) => b[1].count - a[1].count || (a[0] < b[0] ? -1 : 1));
  out.push("", `The colours of the vector shapes and of the text of pages ${ranges(done)}, most used first. The colours inside images are not read.`);
  if (sorted.length === 0) out.push("", "None: these pages draw no shape and no text in colour.");
  for (const [colour, { count, pages: on }] of sorted.slice(0, MAX_COLOURS)) {
    out.push(`- ${colour} ${rgb(colour)}: ${count} use(s), page(s) ${ranges([...on])}`);
  }
  if (sorted.length > MAX_COLOURS) out.push(`- … and ${sorted.length - MAX_COLOURS} less used colour(s).`);
  if (imaged.length) out.push("", `Images on page(s): ${imaged.join(", ")}.`);
  if (done.length < pages.length) out.push("", `The colours of page(s) ${ranges(pages.slice(done.length))} were not read in time: ask for them with pages.`);
  return out;
}

function rgb(hex) {
  const v = Number.parseInt(hex.slice(1), 16);
  return `rgb(${(v >> 16) & 255}, ${(v >> 8) & 255}, ${v & 255})`;
}

/** Writes page numbers as "1-3, 5". */
export function ranges(numbers) {
  const sorted = [...new Set(numbers)].sort((a, b) => a - b);
  const out = [];
  for (let i = 0; i < sorted.length; i++) {
    let j = i;
    while (j + 1 < sorted.length && sorted[j + 1] === sorted[j] + 1) j++;
    out.push(j > i ? `${sorted[i]}-${sorted[j]}` : `${sorted[i]}`);
    i = j;
  }
  return out.join(",");
}
