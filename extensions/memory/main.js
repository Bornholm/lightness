// Memory: the agent keeps lasting memories in the files of the workspace
// (MEMORY.md and memory/<name>.md) and writes them itself with its file
// tools. This extension writes nothing: it gives the agent memory_recall,
// which ranks the memories for a query, and shows them in a side panel.
import { connect } from "./lightness-sdk.js";
import { fatal, h, mount } from "./dom.js";
import { loadMemories, rank, recall } from "./rank.js";
import { remember } from "./remember.js";

const root = /** @type {HTMLElement} */ (document.getElementById("root"));

const TYPE_LABELS = { user: "Utilisateur", feedback: "Retour", project: "Projet", reference: "Référence" };

const plural = (n, one, many) => `${n} ${n > 1 ? many : one}`;

// ---- Panel ---------------------------------------------------------------

/** @param {import("./lightness-sdk.js").Lightness} lightness */
async function showPanel(lightness) {
  /** @type {Awaited<ReturnType<typeof loadMemories>> | null} */
  let store = null;
  /** Paths of the memories whose text is shown. */
  const open = new Set();

  const search = h("input", { type: "search", id: "search", autocomplete: "off", spellcheck: "false", placeholder: "Mots clés" });
  const status = h("p", { class: "status", role: "status" });
  const list = h("div", { class: "memories" });
  const refresh = h("button", { type: "button", class: "quiet", onclick: () => void load(true) }, "Actualiser");

  mount(
    root,
    h("h1", { class: "sr-only" }, "Mémoire"),
    h("div", { class: "field" }, h("label", { for: "search" }, "Rechercher dans la mémoire"), search),
    h("div", { class: "head" }, status, refresh),
    list,
  );
  search.addEventListener("input", draw);

  function item(memory) {
    const id = `memory-${memory.path.replace(/[^a-z0-9]/gi, "-")}`;
    const expanded = open.has(memory.path);
    const toggle = h(
      "button",
      {
        type: "button",
        class: "memory-toggle",
        "aria-expanded": expanded ? "true" : "false",
        "aria-controls": id,
        onclick: () => {
          if (open.has(memory.path)) open.delete(memory.path);
          else open.add(memory.path);
          draw();
          /** @type {HTMLElement | null} */ (list.querySelector(`[aria-controls="${id}"]`))?.focus();
        },
      },
      h("span", { class: "memory-name" }, memory.name),
      h("span", { class: memory.type ? `type type-${memory.type}` : "type" }, memory.type ? TYPE_LABELS[memory.type] : "Sans type"),
      memory.description ? h("span", { class: "memory-description" }, memory.description) : null,
    );
    return h(
      "li",
      null,
      toggle,
      expanded
        ? h(
            "div",
            { id, class: "memory-text" },
            h("p", { class: "hint" }, memory.path, memory.hasHeader ? null : " (sans en-tête)"),
            h("div", { class: "body" }, memory.body || "Ce souvenir est vide."),
          )
        : null,
    );
  }

  function draw() {
    if (!store) return;
    const { memories, missing, unreadable } = store;
    const notes = [];
    if (missing.length) notes.push(h("p", { class: "hint" }, "Lignes de l'index sans fichier : ", missing.map((m) => m.path).join(", "), "."));
    if (unreadable.length) notes.push(h("p", { class: "hint" }, "Fichiers illisibles : ", unreadable.map((m) => m.path).join(", "), "."));

    if (memories.length === 0) {
      status.textContent = "";
      mount(
        list,
        h(
          "div",
          { class: "empty" },
          h("p", null, "Aucun souvenir pour l'instant."),
          h("p", { class: "hint" }, "Demandez à l'agent de retenir quelque chose : il l'enregistre dans le fichier MEMORY.md et le dossier memory/ du workspace, et ce panneau le montrera."),
        ),
        notes,
      );
      return;
    }

    const query = /** @type {HTMLInputElement} */ (search).value.trim();
    const shown = query ? rank(memories, query).map((r) => r.memory) : memories;
    status.textContent = query
      ? shown.length
        ? `${plural(shown.length, "souvenir correspond", "souvenirs correspondent")} à « ${query} »${shown.length > 1 ? ", du plus pertinent au moins pertinent" : ""}.`
        : `Aucun souvenir ne correspond à « ${query} ».`
      : plural(memories.length, "souvenir", "souvenirs");
    mount(list, shown.length ? h("ul", { class: "memory-list" }, shown.map(item)) : null, notes);
  }

  async function load(user) {
    refresh.setAttribute("disabled", "");
    if (user) status.textContent = "Chargement…";
    try {
      store = await loadMemories(lightness.files);
      for (const path of [...open]) if (!store.memories.some((m) => m.path === path)) open.delete(path);
      draw();
    } catch (err) {
      status.textContent = "";
      mount(list, h("p", { class: "error", role: "alert" }, "La mémoire n'a pas pu être lue : ", err instanceof Error ? err.message : String(err)));
    } finally {
      refresh.removeAttribute("disabled");
    }
  }

  await load(false);

  // The agent writes memories during the conversation: read them again
  // each time the host says the files changed.
  lightness.files.onChange(() => void load(false));
}

// ---- Start ---------------------------------------------------------------

connect()
  .then((lightness) => {
    lightness.registerTool("recall", async (args) => recall(await loadMemories(lightness.files), args?.query, args?.limit));
    lightness.onCommand("remember", (args) => remember(args));
    lightness.panel("list", () => showPanel(lightness));
  })
  .catch(fatal);
