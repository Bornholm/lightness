// What the agent's tools answer, as text. Kept apart from the page so that
// it runs without one.
import { Catalog, kindOf, scan } from "./catalog.js";
import { NO_DESIGN_SYSTEM, readSettings, use } from "./compose.js";
import { atomsOf, briefOf, isDesignSystem } from "./plugin.js";

/** The kind of the collections this extension reads. */
export const KIND = "design";

/**
 * Opens a collection as a source of the catalogue: its listing, and a
 * reader that gives the text of files, null for one that is missing, too
 * large or not text. api is the collections API of the SDK.
 */
export async function openSource(api, collection) {
  const { files } = await api.files(collection.key);
  const sizes = new Map(files.map((file) => [file.path, file.size]));
  return {
    key: collection.key,
    name: collection.name,
    files,
    async read(paths) {
      const out = new Map();
      const wanted = [...new Set(paths)].filter((path) => sizes.has(path));
      if (wanted.length === 0) return out;
      for (const file of await api.read(collection.key, wanted)) {
        if (typeof file.text === "string") out.set(file.path, file.text);
        else out.set(file.path, file.empty ? "" : null);
      }
      return out;
    },
  };
}

/** Reads every design collection the person may read into one catalogue. */
export async function loadCatalog(api) {
  const collections = (await api.list()).filter((collection) => collection.kind === KIND);
  const sources = new Map();
  const indexes = [];
  for (const collection of collections) {
    const source = await openSource(api, collection);
    sources.set(collection.key, source);
    // A collection that cannot be read does not hide the others.
    try {
      indexes.push(await scan(source));
    } catch (err) {
      indexes.push({ source: collection.key, name: source.name, plugins: [], craft: [], frames: "", atoms: {}, skills: {}, problems: [String(err?.message ?? err)] });
    }
  }
  return { catalog: new Catalog(indexes), sources };
}

const cut = (text, max) => {
  const line = text.replace(/\s+/g, " ").trim();
  return line.length > max ? line.slice(0, max - 1).trimEnd() + "…" : line;
};

const NO_COLLECTION =
  "No design collection is available: the administrator has to add one of kind \"design\" to the definitions directory, turn it on, and allow it to your role.";

export function search({ catalog }, args = {}) {
  if (catalog.indexes.length === 0) return NO_COLLECTION;
  const limit = Math.min(50, Math.max(1, Number.isInteger(args.limit) ? args.limit : 20));
  const kind = args.kind === "design-system" ? "design-system" : "";
  let hits = catalog.search({ query: String(args.query ?? ""), mode: String(args.mode ?? ""), kind, tag: String(args.tag ?? "") });
  if (args.kind === "plugin") hits = hits.filter((entry) => !isDesignSystem(entry));
  // What could not be read is said, or a plugin is missing without a reason.
  const problems = catalog.indexes.flatMap((index) => index.problems.map((problem) => `${index.source}: ${problem}`));
  const unread = problems.length ? `\n${problems.length} item(s) of the collections could not be read and are missing from the results (say so only if the user looks for one of them): ${problems.slice(0, 5).map((p) => cut(p, 200)).join(" ; ")}${problems.length > 5 ? " ; …" : ""}` : "";
  if (hits.length === 0) return `Nothing matches. Try fewer or other words, or call design_search without a query to list everything.${unread}`;
  const lines = hits.slice(0, limit).map((entry) => {
    const what = isDesignSystem(entry) ? "design system" : entry.mode !== "" ? entry.mode : kindOf(entry);
    return `- ${entry.id} [${what}] ${entry.title}: ${cut(entry.description, 160)}`;
  });
  const more = hits.length > limit ? `\n… and ${hits.length - limit} more: narrow the query, or raise limit.` : "";
  return `${hits.length} result(s). Use a plugin with design_use; pass a design system as its design_system.\n${lines.join("\n")}${more}${unread}`;
}

export function show({ catalog }, args = {}) {
  if (catalog.indexes.length === 0) return NO_COLLECTION;
  const entry = catalog.find(String(args.id ?? ""));
  const lines = [`${entry.id}: ${entry.title}`, `Collection: ${entry.source}`, `Kind: ${isDesignSystem(entry) ? "design system" : kindOf(entry)}${entry.mode !== "" && !isDesignSystem(entry) ? `, mode ${entry.mode}` : ""}`];
  if (entry.license !== "") lines.push(`Licence: ${entry.license}`);
  if (entry.author !== "") lines.push(`Author: ${entry.author}`);
  if (entry.category !== "") lines.push(`Category: ${entry.category}`);
  if (entry.tags.length) lines.push(`Tags: ${entry.tags.join(", ")}`);
  if (!entry.supported) lines.push(`Cannot be used here: ${entry.unsupported_reason}`);
  if (entry.description !== "") lines.push("", entry.description);
  const brief = briefOf(entry, String(args.lang ?? "en"));
  if (brief !== "") lines.push("", `What it is for: ${brief}`);
  if (entry.inputs.length) {
    lines.push("", "Inputs:");
    for (const input of entry.inputs) {
      const notes = [input.required ? "required" : "optional", input.type, input.options.length ? `one of ${input.options.join(", ")}` : "", input.default !== null ? `default ${input.default}` : ""].filter(Boolean);
      lines.push(`- ${input.name} (${notes.join(", ")})${input.description !== "" ? `: ${input.description}` : ""}`);
    }
  }
  if (atomsOf(entry).length) lines.push("", `Steps: ${entry.stages.map((stage) => stage.id || stage.atoms.join("+")).join(" → ")}`);
  if (entry.craft.length) lines.push(`Craft rules: ${entry.craft.join(", ")}`);
  if (entry.design_system !== "" && !isDesignSystem(entry)) lines.push(`Design system it imposes: ${entry.design_system}`);
  return lines.join("\n");
}

export async function compose(state, workspace, args = {}, lang = "en") {
  const { catalog, sources } = state;
  if (catalog.indexes.length === 0) return NO_COLLECTION;
  const entry = catalog.find(String(args.plugin ?? ""), (candidate) => !isDesignSystem(candidate));
  const inputs = {};
  for (const [name, value] of Object.entries(args.inputs && typeof args.inputs === "object" ? args.inputs : {})) inputs[name] = String(value);
  const settings = await readSettings(workspace);
  const result = await use(catalog, sources, workspace, entry, {
    designSystem: typeof args.design_system === "string" ? args.design_system : "",
    defaultDesignSystem: settings.design_system,
    craft: Array.isArray(args.craft) ? args.craft.map(String) : [],
    inputs,
    brief: typeof args.brief === "string" ? args.brief : "",
    lang,
    force: args.force === true,
  });
  const notes = [`Wrote ${result.files.length} files under .design/. This is .design/BRIEF.md: follow it now.`];
  if (result.design_system !== "") notes.push(`Design system: ${result.design_system}.`);
  else notes.push(`No design system: pass design_system to use one (design_search with kind "design-system" lists them), or "${NO_DESIGN_SYSTEM}" is what you got.`);
  for (const warning of result.warnings) notes.push(`Warning: ${warning}.`);
  return `${notes.join("\n")}\n\n${result.brief}`;
}
