// design_screenshot and design_pdf: a picture of a deliverable for the
// agent to check, and a PDF of a page. An HTML page or an SVG picture is
// rendered by the server, in a browser, from the published files; a page of
// a PDF is drawn here with pdf.js.

/** Where the screenshots go when the agent names no file. */
export const SHOTS_DIR = ".design/screenshots";

export const LIMITS = {
  minWidth: 320,
  maxWidth: 3840,
  minHeight: 200,
  maxHeight: 4096,
};

const PAPERS = ["A3", "A4", "A5", "Letter", "Legal"];

/** The kind of file a path names, by its suffix. */
export function kindOf(path) {
  const lower = path.toLowerCase();
  if (lower.endsWith(".pdf")) return "pdf";
  if (lower.endsWith(".html") || lower.endsWith(".htm")) return "html";
  if (lower.endsWith(".svg")) return "svg";
  return null;
}

/** The path of a file of the workspace, as given by the agent. */
function workspacePath(value, name) {
  if (typeof value !== "string" || !value.trim()) throw new Error(`${name} is required: a path of the workspace.`);
  const path = value.trim().replace(/^\.\/+/, "");
  if (path.startsWith("/") || path.split("/").some((segment) => segment === ".." || segment === "")) {
    throw new Error(`${name} must be a path relative to the root of the workspace, without "..".`);
  }
  return path;
}

function integer(value, name, min, max, fallback) {
  if (value === undefined || value === null) return fallback;
  if (!Number.isInteger(value) || value < min || value > max) throw new Error(`${name} must be an integer between ${min} and ${max}.`);
  return value;
}

/** The default file of a screenshot: one per page, under .design/screenshots/. */
export function shotPath(path, page) {
  const name = path.replace(/\//g, "--");
  return `${SHOTS_DIR}/${page ? `${name}-p${page}` : name}.png`;
}

/** The default file of a PDF: next to the page, with the suffix .pdf. */
export function pdfPath(path) {
  return path.replace(/\.(html?|svg)$/i, "") + ".pdf";
}

/** Explains a refusal of the host in words the agent can act on. */
function explainRender(err) {
  const code = err && typeof err === "object" ? err.code : "";
  if (code === "render_unavailable") return "This instance has no rendering service: screenshots of HTML pages and PDF printing are not available. Ask an administrator.";
  if (code === "not_published") return "The page is not among the saved files yet. Write it first.";
  if (code === "capability_denied") return "The design extension is not approved for rendering on this instance. Ask an administrator.";
  if (code === "render_busy") return "Two renderings are already running for this person. Wait for them to finish, then try again.";
  if (code === "render_timeout") return "The rendering took too long. Make the page lighter, or capture the window instead of the whole page.";
  if (code === "render_failed") return "The browser could not load the page. Check that it is valid HTML and loads nothing from another site.";
  if (code === "invalid") return `The rendering service refused the request: ${err.message}`;
  return err instanceof Error ? err.message : String(err);
}

/**
 * Takes a screenshot. lightness is the SDK; drawPdfPage(bytes, page, width)
 * returns the PNG of a page of a PDF and its size.
 */
export async function screenshot(lightness, args, drawPdfPage) {
  const path = workspacePath(args.path, "path");
  const kind = kindOf(path);
  if (!kind) return { content: "Only an HTML page, an SVG picture or a PDF can be captured.", status: "error" };

  const width = integer(args.width, "width", LIMITS.minWidth, LIMITS.maxWidth, 1280);

  if (kind === "pdf") {
    const page = integer(args.page, "page", 1, 100000, 1);
    const output = args.output === undefined ? shotPath(path, page) : workspacePath(args.output, "output");
    if (!output.toLowerCase().endsWith(".png")) return { content: "output must end with .png.", status: "error" };
    const bytes = await lightness.files.readBytes(path);
    const shot = await drawPdfPage(bytes, page, width);
    await lightness.files.writeBytes(output, shot.png);
    return {
      content: `Page ${page} of ${shot.pages} of ${path}, ${shot.width}×${shot.height} pixels, written to ${output}.`,
      images: [output],
    };
  }

  if (args.page !== undefined) return { content: "page applies to a PDF only.", status: "error" };
  const height = integer(args.height, "height", LIMITS.minHeight, LIMITS.maxHeight, 800);
  const fullPage = args.full_page === true;
  const output = args.output === undefined ? shotPath(path) : workspacePath(args.output, "output");
  if (!output.toLowerCase().endsWith(".png")) return { content: "output must end with .png.", status: "error" };

  try {
    await lightness.render.screenshot(path, output, { width, height, full_page: fullPage });
  } catch (err) {
    return { content: explainRender(err), status: "error" };
  }

  const what = fullPage ? `the whole page, ${width} pixels wide` : `a window of ${width}×${height} pixels`;
  return { content: `Screenshot of ${path} (${what}) written to ${output}.`, images: [output] };
}

/** Prints an HTML page or an SVG picture to PDF. */
export async function print(lightness, args) {
  const path = workspacePath(args.path, "path");
  const kind = kindOf(path);
  if (kind !== "html" && kind !== "svg") return { content: "Only an HTML page or an SVG picture can be printed to PDF.", status: "error" };
  const output = args.output === undefined ? pdfPath(path) : workspacePath(args.output, "output");
  if (!output.toLowerCase().endsWith(".pdf")) return { content: "output must end with .pdf.", status: "error" };
  if (args.paper !== undefined && !PAPERS.includes(args.paper)) return { content: `paper is one of ${PAPERS.join(", ")}.`, status: "error" };

  let written;
  try {
    written = await lightness.render.pdf(path, output, { paper: args.paper, landscape: args.landscape === true });
  } catch (err) {
    return { content: explainRender(err), status: "error" };
  }

  const size = args.paper ? `${args.paper}${args.landscape ? " landscape" : ""}` : "the page size of its CSS @page rule, A4 when it has none";
  return {
    content: `${path} printed to ${output} (${Math.max(1, Math.round((written?.size ?? 0) / 1024))} KiB, ${size}). Call design_screenshot on ${output} to check a page.`,
  };
}
