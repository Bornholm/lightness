// PDF reader: shows a PDF of the workspace with pdf.js, bundled in the
// package. The frame of an extension has no origin, no network, no Worker
// from a URL, no WebAssembly and no eval, so pdf.js runs here on the main
// thread ("fake worker"), with JavaScript decoders and the fonts of the
// system for the fonts a document does not embed.
import { connect } from "./lightness-sdk.js";
import { fatal, h, mount } from "./dom.js";
// The worker module first: it sets globalThis.pdfjsWorker, which pdf.js then
// uses on this thread instead of starting a Worker.
import "./pdfjs/pdf.worker.min.mjs";
import * as pdfjs from "./pdfjs/pdf.min.mjs";
import { readPdf } from "./read.js";

const root = /** @type {HTMLElement} */ (document.getElementById("root"));

/** 100 % shows a page at its printed size: 72 PDF units are 96 CSS pixels. */
const CSS_UNITS = pdfjs.PixelsPerInch.PDF_TO_CSS_UNITS;
const ZOOMS = [0.25, 0.5, 0.75, 1, 1.25, 1.5, 2, 3, 4];
const MIN_ZOOM = 0.1;
const MAX_ZOOM = 8;
/** Pixels of one canvas at most, and pixels of one side: beyond, the canvas is blurred rather than failing. */
const MAX_CANVAS_PIXELS = 16_777_216;
const MAX_CANVAS_SIDE = 16_384;
const PAGE_GAP = 12;

/** What pdf.js may use under the policy of the frame. */
const wasmUrl = new URL("./pdfjs/wasm/", import.meta.url).href;
const OPTIONS = {
  // No WebAssembly: the worker imports the JavaScript decoders of JPEG 2000
  // and JBIG2 from wasmUrl instead (files of the package, script-src 'self').
  useWasm: false,
  wasmUrl,
  // Nothing is fetched: no cMapUrl, no standardFontDataUrl, no iccUrl, and
  // no fetch from the worker side either.
  useWorkerFetch: false,
  // Fonts a document does not embed fall back on the fonts of the system.
  useSystemFonts: true,
  // The renderer worker needs a Worker from a URL: render on this thread.
  disableWorkerRendering: true,
  enableXfa: false,
  // Without a URL, range and stream loading are moot: the data is given.
  disableRange: true,
  disableStream: true,
  disableAutoFetch: true,
  verbosity: 0,
  // pdf.js 6 has no isEvalSupported option any more: it never compiles code
  // at run time, which the policy of the frame forbids anyway.
};

const number = new Intl.NumberFormat("fr-FR");
const percent = (zoom) => `${Math.round(zoom * 100)} %`;

/**
 * @typedef {{
 *   num: number,
 *   el: HTMLElement,
 *   width: number, height: number, userUnit: number,
 *   proxy: any,
 *   canvas: HTMLCanvasElement | null,
 *   drawn: number,
 *   task: any,
 *   text: "none" | "pending" | "done",
 *   visible: boolean,
 * }} PageView
 * width and height are the CSS size of the page at 100 %.
 */

/** @param {import("./lightness-sdk.js").Lightness} lightness */
function start(lightness) {
  if (typeof lightness.viewer !== "function" || typeof lightness.files.readBytes !== "function") {
    throw new Error("cette version du SDK ne connaît pas les afficheurs de fichiers.");
  }

  let path = "";
  /** @type {any} */
  let doc = null;
  /** @type {PageView[]} */
  let pages = [];
  /** @type {"fit" | number} */
  let zoom = "fit";
  let current = 1;
  let generation = 0;
  let ratio = window.devicePixelRatio || 1;

  // ---- Toolbar -----------------------------------------------------------

  const prev = h("button", { type: "button", class: "quiet icon", "aria-label": "Page précédente", "aria-keyshortcuts": "P K", onclick: () => goTo(current - 1, true) }, "‹");
  const next = h("button", { type: "button", class: "quiet icon", "aria-label": "Page suivante", "aria-keyshortcuts": "N J", onclick: () => goTo(current + 1, true) }, "›");
  const pageInput = /** @type {HTMLInputElement} */ (h("input", { type: "text", id: "page", inputmode: "numeric", autocomplete: "off", size: 4, "aria-describedby": "page-count" }));
  const pageCount = h("span", { id: "page-count", class: "count" });
  const zoomOut = h("button", { type: "button", class: "quiet icon", "aria-label": "Zoom arrière", "aria-keyshortcuts": "-", onclick: () => stepZoom(-1) }, "−");
  const zoomIn = h("button", { type: "button", class: "quiet icon", "aria-label": "Zoom avant", "aria-keyshortcuts": "+", onclick: () => stepZoom(1) }, "+");
  const zoomLabel = h("span", { class: "zoom", "aria-hidden": "true" });
  const fit = h("button", { type: "button", class: "quiet", "aria-label": "Ajuster à la largeur", "aria-keyshortcuts": "0", "aria-pressed": "true", onclick: () => setZoom("fit") }, "Largeur");
  const announce = h("p", { class: "sr-only", role: "status" });
  const controls = [prev, next, pageInput, zoomOut, zoomIn, fit];

  const scroller = h("div", { class: "scroller", tabindex: "0", role: "region", "aria-label": "Document" });
  const sheet = h("div", { class: "sheet" });

  const heading = h("h1", { class: "sr-only" }, "Lecteur PDF");
  mount(
    root,
    heading,
    h(
      "div",
      { class: "toolbar", role: "group", "aria-label": "Commandes du lecteur" },
      h("div", { class: "group" }, prev, next, h("label", { for: "page", class: "page-label" }, "Page"), pageInput, pageCount),
      h("div", { class: "group" }, zoomOut, zoomLabel, zoomIn, fit),
    ),
    scroller,
    announce,
  );
  mount(scroller, sheet);

  pageInput.addEventListener("keydown", (event) => {
    if (event.key === "Enter") {
      event.preventDefault();
      commitPage();
    } else if (event.key === "Escape") {
      pageInput.value = String(current);
    }
  });
  pageInput.addEventListener("change", commitPage);
  function commitPage() {
    const n = Number.parseInt(pageInput.value, 10);
    if (Number.isFinite(n) && pages.length) goTo(Math.min(pages.length, Math.max(1, n)), true);
    else pageInput.value = String(current);
  }

  function setEnabled(enabled) {
    for (const c of controls) /** @type {HTMLButtonElement} */ (c).disabled = !enabled;
    if (enabled) updateControls();
  }

  function updateControls() {
    const total = pages.length;
    /** @type {HTMLButtonElement} */ (prev).disabled = current <= 1;
    /** @type {HTMLButtonElement} */ (next).disabled = current >= total;
    if (document.activeElement !== pageInput) pageInput.value = total ? String(current) : "";
    pageCount.textContent = total ? `sur ${number.format(total)}` : "";
    const z = scale();
    zoomLabel.textContent = total ? percent(z) : "";
    /** @type {HTMLButtonElement} */ (zoomOut).disabled = !total || z <= ZOOMS[0] + 1e-6;
    /** @type {HTMLButtonElement} */ (zoomIn).disabled = !total || z >= ZOOMS[ZOOMS.length - 1] - 1e-6;
    fit.setAttribute("aria-pressed", String(zoom === "fit"));
    // A button that turns disabled under the focus hands it to its pair, so
    // that the keyboard does not fall back to the top of the page.
    const pairs = [[prev, next], [next, prev], [zoomOut, zoomIn], [zoomIn, zoomOut]];
    for (const [from, to] of pairs) {
      if (document.activeElement === from && /** @type {HTMLButtonElement} */ (from).disabled && !(/** @type {HTMLButtonElement} */ (to).disabled)) to.focus();
    }
  }

  // ---- Layout ------------------------------------------------------------

  /** The zoom in effect: a number, or the width of the widest page fitted. */
  function scale() {
    if (zoom !== "fit") return zoom;
    if (!pages.length) return 1;
    const widest = Math.max(...pages.map((p) => p.width));
    const room = scroller.clientWidth - 2 * PAGE_GAP;
    return Math.min(MAX_ZOOM, Math.max(MIN_ZOOM, room / widest));
  }

  function sizePage(p, z) {
    p.el.style.width = `${Math.floor(p.width * z)}px`;
    p.el.style.height = `${Math.floor(p.height * z)}px`;
    // The text layer scales with this variable, without being laid out again.
    p.el.style.setProperty("--total-scale-factor", String(z * CSS_UNITS * p.userUnit));
  }

  /** Sizes every page for the zoom, keeping the current page in view. */
  function relayout() {
    if (!pages.length) return;
    const anchor = pages[current - 1];
    const offset = anchor ? (scroller.scrollTop - anchor.el.offsetTop) / Math.max(1, anchor.el.offsetHeight) : 0;
    const z = scale();
    for (const p of pages) sizePage(p, z);
    if (anchor) scroller.scrollTop = anchor.el.offsetTop + offset * anchor.el.offsetHeight;
    updateControls();
    for (const p of pages) if (p.visible) want(p);
  }

  function setZoom(next) {
    zoom = next === "fit" ? "fit" : Math.min(MAX_ZOOM, Math.max(MIN_ZOOM, next));
    relayout();
    announce.textContent = zoom === "fit" ? `Ajusté à la largeur, ${percent(scale())}.` : `Zoom ${percent(scale())}.`;
  }

  function stepZoom(direction) {
    const z = scale();
    const steps = direction > 0 ? ZOOMS.filter((s) => s > z + 1e-6) : ZOOMS.filter((s) => s < z - 1e-6).reverse();
    if (steps.length) setZoom(steps[0]);
  }

  function goTo(n, say) {
    if (!pages.length) return;
    const target = Math.min(pages.length, Math.max(1, n));
    current = target;
    scroller.scrollTop = pages[target - 1].el.offsetTop - PAGE_GAP;
    updateControls();
    if (say) announce.textContent = `Page ${number.format(target)} sur ${number.format(pages.length)}.`;
  }

  // The current page is the one under the first third of the view.
  let tracking = false;
  scroller.addEventListener("scroll", () => {
    if (tracking) return;
    tracking = true;
    requestAnimationFrame(() => {
      tracking = false;
      if (!pages.length) return;
      const line = scroller.scrollTop + scroller.clientHeight / 3;
      let lo = 0, hi = pages.length - 1;
      while (lo < hi) {
        const mid = (lo + hi) >> 1;
        const el = pages[mid].el;
        if (el.offsetTop + el.offsetHeight + PAGE_GAP < line) lo = mid + 1;
        else hi = mid;
      }
      if (current !== lo + 1) {
        current = lo + 1;
        updateControls();
      }
    });
  });

  let resizing = false;
  new ResizeObserver(() => {
    if (resizing) return;
    resizing = true;
    requestAnimationFrame(() => {
      resizing = false;
      const dpr = window.devicePixelRatio || 1;
      if (dpr !== ratio) {
        ratio = dpr;
        for (const p of pages) p.drawn = 0;
      }
      if (zoom === "fit" || pages.some((p) => p.visible && !p.drawn)) relayout();
    });
  }).observe(scroller);

  // ---- Keyboard ----------------------------------------------------------

  document.addEventListener("keydown", (event) => {
    const target = event.target;
    if (event.altKey || event.ctrlKey || event.metaKey || !pages.length) return;
    if (target instanceof Element && target.closest("input, textarea, select, [contenteditable]")) return;
    let handled = true;
    switch (event.key) {
      case "n": case "j": goTo(current + 1, true); break;
      case "p": case "k": goTo(current - 1, true); break;
      case "Home": goTo(1, true); break;
      case "End": goTo(pages.length, true); break;
      case "+": case "=": stepZoom(1); break;
      case "-": stepZoom(-1); break;
      case "0": setZoom("fit"); break;
      default: handled = false;
    }
    if (handled) event.preventDefault();
  });

  // ---- Rendering ---------------------------------------------------------

  const observer = new IntersectionObserver(
    (entries) => {
      for (const entry of entries) {
        const p = pages.find((page) => page.el === entry.target);
        if (!p) continue;
        p.visible = entry.isIntersecting;
        if (p.visible) want(p);
        else release(p);
      }
    },
    // Pages half a view away are drawn before they show.
    { root: scroller, rootMargin: "50% 0px" },
  );

  /** Pages to draw, one at a time: pdf.js shares this thread with the view. */
  const queue = new Set();
  let drawing = false;

  function want(p) {
    if (p.drawn !== scale() * ratio) queue.add(p);
    pump();
  }

  function pump() {
    if (drawing) return;
    let best = null;
    for (const p of queue) {
      if (!p.visible || pages[p.num - 1] !== p) {
        queue.delete(p);
        continue;
      }
      if (!best || Math.abs(p.num - current) < Math.abs(best.num - current)) best = p;
    }
    if (!best) return;
    queue.delete(best);
    drawing = true;
    draw(best)
      .catch((err) => pageError(best, err))
      .finally(() => {
        drawing = false;
        pump();
      });
  }

  /** Frees the canvas of a page far from the view. */
  function release(p) {
    queue.delete(p);
    p.task?.cancel();
    p.task = null;
    if (p.canvas) {
      p.canvas.width = 0;
      p.canvas.height = 0;
      p.canvas.remove();
      p.canvas = null;
    }
    p.drawn = 0;
  }

  /** @param {PageView} p */
  async function draw(p) {
    const mine = generation;
    const z = scale();
    const key = z * ratio;
    if (p.drawn === key) return;
    p.proxy ??= await doc.getPage(p.num);
    if (mine !== generation || !p.visible) return;

    // The real size of this page, which may differ from the first one.
    const unit = p.proxy.getViewport({ scale: CSS_UNITS });
    if (Math.abs(unit.width - p.width) > 0.5 || Math.abs(unit.height - p.height) > 0.5 || unit.userUnit !== p.userUnit) {
      p.width = unit.width;
      p.height = unit.height;
      p.userUnit = unit.userUnit;
      // A wider page changes the fitted zoom of every page: lay out again,
      // relayout queues this page for the new zoom.
      if (zoom === "fit") {
        relayout();
        return;
      }
      sizePage(p, z);
    }

    const viewport = p.proxy.getViewport({ scale: z * CSS_UNITS });

    // Sharp on a dense screen: the canvas has the pixels of the device,
    // bounded so that a large zoom does not exhaust the memory.
    let out = ratio;
    const area = viewport.width * viewport.height;
    if (area * out * out > MAX_CANVAS_PIXELS) out = Math.sqrt(MAX_CANVAS_PIXELS / area);
    out = Math.min(out, MAX_CANVAS_SIDE / viewport.width, MAX_CANVAS_SIDE / viewport.height);

    const canvas = /** @type {HTMLCanvasElement} */ (h("canvas", { "aria-hidden": "true" }));
    canvas.width = Math.max(1, Math.floor(viewport.width * out));
    canvas.height = Math.max(1, Math.floor(viewport.height * out));
    const task = p.proxy.render({ canvas, viewport, transform: out !== 1 ? [out, 0, 0, out, 0, 0] : undefined });
    p.task = task;
    try {
      await task.promise;
    } catch (err) {
      if (err instanceof pdfjs.RenderingCancelledException || /** @type {any} */ (err)?.name === "RenderingCancelledException") return;
      throw err;
    } finally {
      if (p.task === task) p.task = null;
    }
    if (mine !== generation || !p.visible) {
      canvas.width = 0;
      return;
    }
    // Swap only once drawn: a zoom shows the old page until the new one is ready.
    if (p.canvas) {
      p.canvas.width = 0;
      p.canvas.replaceWith(canvas);
    } else p.el.prepend(canvas);
    p.canvas = canvas;
    p.drawn = key;
    p.el.removeAttribute("aria-busy");

    // The text layer follows the zoom through --total-scale-factor: it is
    // laid out once per page.
    if (p.text === "none") {
      p.text = "pending";
      const layer = h("div", { class: "textLayer" });
      const text = new pdfjs.TextLayer({ textContentSource: p.proxy.streamTextContent(), container: layer, viewport });
      try {
        await text.render();
        if (mine !== generation) return;
        p.el.append(layer);
        p.text = "done";
      } catch {
        // A page whose text cannot be read stays an image.
        p.text = "done";
      }
    }
    if (p.drawn !== scale() * ratio) want(p);
  }

  function pageError(p, err) {
    if (!p.el.querySelector(".page-error")) {
      p.el.append(h("p", { class: "page-error" }, `La page ${p.num} n'a pas pu être affichée : ${err instanceof Error ? err.message : String(err)}`));
    }
    p.el.removeAttribute("aria-busy");
  }

  // ---- Document ----------------------------------------------------------

  function clear() {
    observer.disconnect();
    queue.clear();
    for (const p of pages) release(p);
    pages = [];
  }

  function showMessage(text, kind) {
    clear();
    mount(sheet, h("p", kind === "error" ? { class: "error", role: "alert" } : { class: "status" }, text));
    setEnabled(false);
    pageCount.textContent = "";
    zoomLabel.textContent = "";
  }

  function readError(err) {
    const e = /** @type {any} */ (err);
    if (e?.code === "too_large") return "Ce PDF dépasse 16 Mio : il est trop grand pour être affiché ici. Ouvrez-le avec un lecteur sur votre poste.";
    if (e?.code === "capability_denied") return `L'extension n'a pas le droit de lire ce fichier : ${e.message}`;
    if (e?.name === "PasswordException") return "Ce PDF est protégé par un mot de passe : ce lecteur ne sait pas l'ouvrir.";
    if (e?.name === "InvalidPDFException") return "Ce fichier n'est pas un PDF lisible : il est vide, abîmé ou d'un autre format.";
    return `Ce PDF n'a pas pu être ouvert : ${err instanceof Error ? err.message : String(err)}`;
  }

  async function open(nextPath) {
    const mine = ++generation;
    const keep = nextPath === path ? current : 1;
    const first = nextPath !== path || !doc;
    path = nextPath;
    scroller.setAttribute("aria-label", `Document ${path}`);
    heading.textContent = path;
    if (first) showMessage("Chargement du document…", "status");
    scroller.setAttribute("aria-busy", "true");

    let loaded = null;
    let firstPage = null;
    try {
      const bytes = await lightness.files.readBytes(path);
      if (mine !== generation) return;
      const task = pdfjs.getDocument({ ...OPTIONS, data: bytes });
      try {
        loaded = await task.promise;
        firstPage = await loaded.getPage(1);
      } catch (err) {
        void task.destroy();
        throw err;
      }
    } catch (err) {
      if (mine !== generation) return;
      const old = doc;
      doc = null;
      showMessage(readError(err), "error");
      scroller.removeAttribute("aria-busy");
      if (old) void old.loadingTask.destroy();
      return;
    }
    if (mine !== generation) {
      void loaded.loadingTask.destroy();
      return;
    }

    // Every page gets the size of the first until it is drawn.
    const unit = firstPage.getViewport({ scale: CSS_UNITS });
    const old = doc;
    clear();
    doc = loaded;
    if (old) void old.loadingTask.destroy();

    pages = Array.from({ length: doc.numPages }, (_, i) => ({
      num: i + 1,
      el: h("div", { class: "page", role: "group", "aria-label": `Page ${i + 1}`, "aria-busy": "true" }),
      width: unit.width,
      height: unit.height,
      userUnit: unit.userUnit,
      proxy: i === 0 ? firstPage : null,
      canvas: null,
      drawn: 0,
      task: null,
      text: /** @type {"none"} */ ("none"),
      visible: false,
    }));
    mount(sheet, pages.map((p) => p.el));
    scroller.removeAttribute("aria-busy");
    setEnabled(true);
    current = Math.min(keep, pages.length);
    relayout();
    goTo(current, false);
    for (const p of pages) observer.observe(p.el);
  }

  // pdf_read: the text and the colours of a PDF, for the agent. It runs in
  // the hidden frame of the extension.
  lightness.registerTool("read", async (args) => {
    // The workspace is /home/user in the shell: its absolute paths are
    // relative ones here.
    const file = String(args?.path ?? "")
      .replace(/^\/home\/user(\/|$)/, "")
      .replace(/^\.?\/+/, "");
    if (!/\.pdf$/i.test(file)) throw new Error("path must name a .pdf file of the workspace");
    let bytes;
    try {
      bytes = await lightness.files.readBytes(file);
    } catch (err) {
      const e = /** @type {any} */ (err);
      if (e?.code === "too_large") throw new Error(`${file} is over 16 MiB: it cannot be read here`);
      throw err;
    }
    try {
      return await readPdf(pdfjs, bytes, { path: file, pages: args?.pages, colors: args?.colors }, OPTIONS);
    } catch (err) {
      const e = /** @type {any} */ (err);
      if (e?.name === "PasswordException") throw new Error(`${file} is protected by a password`);
      if (e?.name === "InvalidPDFException") throw new Error(`${file} is not a readable PDF`);
      throw err;
    }
  });

  // The host waits for the first view a few seconds only: a long document
  // says it is loading, and shows itself when ready.
  lightness.viewer("pdf", (file) => Promise.race([open(file.path).catch((err) => showMessage(readError(err), "error")), new Promise((resolve) => setTimeout(resolve, 2000))]));
}

connect()
  .then(start)
  .catch(fatal);
