// Design: the agent builds pages, dashboards, prototypes and slide decks
// with the methods ("plugins") and the design systems of the collections of
// kind "design" the instance holds. The tools pick a plugin and write its
// brief under .design/ in the workspace; a side panel chooses the design
// system of the workspace. The logic comes from eskiss.
import { connect } from "./lightness-sdk.js";
import { fatal, h, mount } from "./dom.js";
import { compose, loadCatalog, search, show, withWorkspace } from "./tools.js";
import { create } from "./create.js";
import { readSettings, writeSettings } from "./compose.js";
import { join } from "./plugin.js";
import { print, screenshot } from "./shoot.js";

/** Draws a page of a PDF, loading pdf.js at the first capture. */
async function drawPdfPage(bytes, page, width) {
  const { drawPdfPage: draw } = await import("./pdfpage.js");
  return draw(bytes, page, width);
}

const root = /** @type {HTMLElement} */ (document.getElementById("root"));

/** How many design systems the panel shows at once. */
const PAGE = 40;

/** @type {Promise<Awaited<ReturnType<typeof loadCatalog>>> | null} */
let loading = null;

/** Reads the collections once for this frame; again when asked to. */
function catalog(lightness, refresh = false) {
  if (!loading || refresh) {
    loading = loadCatalog(lightness.collections);
    // A failure is not kept: the next call tries again.
    loading.catch(() => {
      loading = null;
    });
  }
  // The collections are read once, the design systems of the workspace at
  // each call: the agent writes them.
  return loading.then((state) => withWorkspace(state, lightness.files));
}

function explain(err) {
  const code = /** @type {any} */ (err)?.code;
  const message = err instanceof Error ? err.message : String(err);
  if (code === "capability_denied") return `The administrator did not grant this extension the capability it needs: ${message}`;
  return message;
}

/** Runs a tool and turns a failure into an error the model reads. */
async function answer(run) {
  try {
    return await run();
  } catch (err) {
    return { content: explain(err), status: "error" };
  }
}

/** The colours a tokens.css declares, in order, without repeats. */
export function swatches(css) {
  const out = [];
  for (const match of css.matchAll(/--[\w-]+\s*:\s*(#[0-9a-fA-F]{3,8})\b/g)) {
    const colour = match[1].toLowerCase();
    if (!out.includes(colour)) out.push(colour);
    if (out.length === 12) break;
  }
  return out;
}

// ---- Panel ---------------------------------------------------------------

/** @param {import("./lightness-sdk.js").Lightness} lightness */
async function showPanel(lightness) {
  let state = null;
  let chosen = "";
  /** The colours of the design systems that were opened, by id. */
  const colours = new Map();

  const input = h("input", { type: "search", id: "search", autocomplete: "off", spellcheck: "false", placeholder: "Nom, catégorie, mot clé" });
  const status = h("p", { class: "status", role: "status" });
  const current = h("p", { class: "chosen-line" });
  const list = h("div");
  const refresh = h("button", { type: "button", class: "quiet", onclick: () => void load(true) }, "Actualiser");

  mount(
    root,
    h("h1", { class: "sr-only" }, "Design"),
    h("p", { class: "hint" }, "Le design system choisi ici s'applique aux prochaines créations de l'agent dans ce workspace, sauf demande contraire."),
    current,
    h("div", { class: "field" }, h("label", { for: "search" }, "Rechercher un design system"), input),
    h("div", { class: "head" }, status, refresh),
    list,
  );
  input.addEventListener("input", draw);

  async function choose(id) {
    try {
      await writeSettings(lightness.files, { design_system: id });
      chosen = id;
      status.textContent = id === "" ? "Plus de design system pour ce workspace." : `« ${id} » est le design system de ce workspace.`;
    } catch (err) {
      status.textContent = `Le choix n'a pas pu être enregistré : ${explain(err)}`;
    }
    draw();
  }

  async function showColours(system) {
    try {
      const path = join(system.path, system.look.tokens);
      const text = (await state.sources.get(system.source).read([path])).get(path) ?? "";
      colours.set(system.id, swatches(text));
    } catch {
      colours.set(system.id, []);
    }
    draw();
    /** @type {HTMLElement | null} */ (list.querySelector(`[data-system="${CSS.escape(system.id)}"] button`))?.focus();
  }

  function item(system) {
    const isChosen = system.id === chosen;
    const shown = colours.get(system.id);
    return h(
      "li",
      { class: isChosen ? "chosen" : null, "data-system": system.id },
      h("div", { class: "system-head" }, h("span", { class: "system-name" }, system.title), system.category !== "" ? h("span", { class: "tag" }, system.category) : null),
      h("span", { class: "system-id" }, system.id),
      system.description !== "" ? h("p", { class: "system-description" }, system.description) : null,
      shown && shown.length
        ? h("ul", { class: "swatches", "aria-label": `Couleurs de ${system.title}` }, shown.map((colour) => h("li", { style: `background:${colour}`, title: colour, "aria-label": colour })))
        : null,
      shown && shown.length === 0 ? h("p", { class: "hint" }, "Ce design system ne déclare pas de couleurs lisibles ici.") : null,
      h(
        "div",
        { class: "actions" },
        h("button", { type: "button", class: "quiet", "aria-pressed": String(isChosen), onclick: () => void choose(isChosen ? "" : system.id) }, isChosen ? "Choisi" : "Choisir"),
        system.look?.tokens && !shown ? h("button", { type: "button", class: "quiet", onclick: () => void showColours(system) }, "Couleurs") : null,
      ),
    );
  }

  function draw() {
    if (!state) return;
    current.textContent = chosen === "" ? "Aucun design system n'est choisi pour ce workspace." : `Design system de ce workspace : ${chosen}`;
    const systems = state.catalog.search({ query: input.value, kind: "design-system" });
    if (state.catalog.indexes.length === 0) {
      mount(list, h("div", { class: "empty" }, h("p", null, "Aucune collection de design n'est disponible."), h("p", { class: "hint" }, "L'administrateur ajoute une collection de type « design » au dossier des définitions, l'active et l'autorise à votre rôle.")));
      return;
    }
    if (systems.length === 0) {
      mount(list, h("p", { class: "hint" }, input.value.trim() === "" ? "Les collections ne contiennent aucun design system." : "Aucun design system ne correspond."));
      return;
    }
    // The chosen one first, then the best matches.
    systems.sort((a, b) => Number(b.id === chosen) - Number(a.id === chosen));
    mount(
      list,
      h("ul", { class: "items systems" }, systems.slice(0, PAGE).map(item)),
      systems.length > PAGE ? h("p", { class: "hint" }, `${systems.length - PAGE} autres : précisez la recherche.`) : null,
    );
  }

  async function load(again = false) {
    status.textContent = "Lecture des collections…";
    refresh.disabled = true;
    try {
      state = await catalog(lightness, again);
      chosen = (await readSettings(lightness.files)).design_system;
      const plugins = state.catalog.entries().filter((entry) => entry.mode !== "design-system" && entry.supported && !entry.hidden).length;
      const systems = state.catalog.search({ kind: "design-system" }).length;
      status.textContent = `${systems} design system${systems > 1 ? "s" : ""}, ${plugins} méthode${plugins > 1 ? "s" : ""} pour l'agent.`;
      const problems = state.catalog.indexes.reduce((n, index) => n + index.problems.length, 0);
      if (problems) status.textContent += ` ${problems} élément${problems > 1 ? "s" : ""} illisible${problems > 1 ? "s" : ""} dans les collections : design_search en donne le détail à l'agent.`;
      draw();
    } catch (err) {
      state = null;
      mount(list, h("p", { class: "error", role: "alert" }, `Les collections n'ont pas pu être lues : ${explain(err)}`));
      status.textContent = "";
    } finally {
      refresh.disabled = false;
    }
  }

  await load();
}

// ---- Start ---------------------------------------------------------------

if (root) {
  connect()
    .then((lightness) => {
      const lang = typeof navigator !== "undefined" && navigator.language ? navigator.language : "en";
      lightness.registerTool("search", (args) => answer(async () => search(await catalog(lightness), args ?? {})));
      lightness.registerTool("show", (args) => answer(async () => show(await catalog(lightness), args ?? {})));
      lightness.registerTool("use", (args) => answer(async () => compose(await catalog(lightness), lightness.files, args ?? {}, lang)));
      lightness.registerTool("create", (args) => answer(async () => create(await catalog(lightness), lightness.files, args ?? {})));
      lightness.registerTool("screenshot", (args) => answer(() => screenshot(lightness, args ?? {}, drawPdfPage)));
      lightness.registerTool("pdf", (args) => answer(() => print(lightness, args ?? {})));
      lightness.panel("gallery", () => showPanel(lightness));
    })
    .catch(fatal);
}
