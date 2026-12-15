// Draws a page of a PDF to a PNG with pdf.js, bundled in the package. As in
// the pdf extension, pdf.js runs on the main thread of the frame, without
// WebAssembly and without network. It is loaded at the first capture only.

/** Pixels of the canvas at most: beyond, the picture is made smaller. */
const MAX_PIXELS = 16_777_216;

const OPTIONS = {
  useWasm: false,
  useWorkerFetch: false,
  useSystemFonts: true,
  disableWorkerRendering: true,
  enableXfa: false,
  disableRange: true,
  disableStream: true,
  disableAutoFetch: true,
  verbosity: 0,
};

let loading = null;

function pdfjs() {
  // The worker module first: it sets globalThis.pdfjsWorker, which pdf.js
  // then uses on this thread instead of starting a Worker.
  loading ??= import("./pdfjs/pdf.worker.min.mjs").then(() => import("./pdfjs/pdf.min.mjs"));
  return loading;
}

/** Returns the PNG of a page, width pixels wide, and the number of pages. */
export async function drawPdfPage(bytes, number, width) {
  const lib = await pdfjs();
  const task = lib.getDocument({ ...OPTIONS, wasmUrl: new URL("./pdfjs/wasm/", import.meta.url).href, data: bytes });
  try {
    const doc = await task.promise;
    if (number > doc.numPages) throw new Error(`The PDF has ${doc.numPages} page${doc.numPages > 1 ? "s" : ""}: there is no page ${number}.`);
    const page = await doc.getPage(number);
    const unit = page.getViewport({ scale: 1 });
    let scale = width / unit.width;
    if (unit.width * unit.height * scale * scale > MAX_PIXELS) scale = Math.sqrt(MAX_PIXELS / (unit.width * unit.height));
    const viewport = page.getViewport({ scale });

    const canvas = document.createElement("canvas");
    canvas.width = Math.floor(viewport.width);
    canvas.height = Math.floor(viewport.height);
    // The print intent draws without requestAnimationFrame, which Chromium
    // does not run in the hidden frame of the tools.
    await page.render({ canvas, viewport, background: "#ffffff", intent: "print" }).promise;

    const blob = await new Promise((resolve, reject) => canvas.toBlob((b) => (b ? resolve(b) : reject(new Error("The page could not be encoded."))), "image/png"));
    return { png: new Uint8Array(await blob.arrayBuffer()), width: canvas.width, height: canvas.height, pages: doc.numPages };
  } finally {
    await task.destroy();
  }
}
