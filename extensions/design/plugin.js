// Reads one plugin directory of a design collection: an OpenDesign plugin
// (SKILL.md with an optional open-design.json), an eskiss plugin (SKILL.md
// with an optional eskiss.yaml), or an OpenDesign design system (DESIGN.md).
// Ported from eskiss (internal/plugin).
import { parseYaml } from "./yaml.js";

export const SKILL_FILE = "SKILL.md";
export const DESIGN_FILE = "DESIGN.md";
export const OPEN_DESIGN_MANIFEST = "open-design.json";
export const ESKISS_MANIFEST = "eskiss.yaml";
export const PACKAGE_MANIFEST = "manifest.json";
export const TOKENS_FILE = "tokens.css";
export const COMPONENTS_FILE = "components.html";
export const MODE_DESIGN_SYSTEM = "design-system";

/** The files of a plugin directory a read needs, when they exist. */
export const PLUGIN_FILES = [SKILL_FILE, DESIGN_FILE, OPEN_DESIGN_MANIFEST, ESKISS_MANIFEST, PACKAGE_MANIFEST];

/** Joins path segments with slashes; "." is the root. */
export function join(...parts) {
  const out = [];
  for (const part of parts.join("/").split("/")) {
    if (part === "" || part === ".") continue;
    if (part === "..") out.pop();
    else out.push(part);
  }
  return out.join("/");
}

export const base = (path) => path.slice(path.lastIndexOf("/") + 1);

/** Cleans a relative path of a manifest; null when it leaves its directory. */
export function clean(path) {
  if (typeof path !== "string" || path === "" || path.startsWith("/") || path.includes("\\")) return null;
  const out = [];
  for (const part of path.split("/")) {
    if (part === "" || part === ".") continue;
    if (part === "..") {
      if (out.length === 0) return null;
      out.pop();
    } else out.push(part);
  }
  return out.join("/") || ".";
}

const str = (value) => (typeof value === "string" ? value : value === null || value === undefined || typeof value === "object" ? "" : String(value));
const list = (value) => (Array.isArray(value) ? value.map(str).filter((s) => s !== "") : []);
const record = (value) => (value !== null && typeof value === "object" && !Array.isArray(value) ? value : {});

function unique(values) {
  const seen = new Set();
  const out = [];
  for (const raw of values) {
    const value = raw.trim();
    if (value !== "" && !seen.has(value)) {
      seen.add(value);
      out.push(value);
    }
  }
  return out;
}

/**
 * Returns the YAML front matter of a Markdown file: {} when it has none.
 * OpenDesign accepts front matter that is not strict YAML; when the reader
 * refuses it, the top-level keys are read line by line.
 */
export function parseFrontmatter(text) {
  const data = text.replace(/^﻿/, "").replace(/\r\n/g, "\n");
  if (!data.startsWith("---\n")) return {};
  const rest = data.slice(4);
  if (rest.startsWith("---")) return {};
  const end = rest.indexOf("\n---");
  if (end < 0) return lenientFrontmatter(data);
  try {
    return record(parseYaml(rest.slice(0, end)));
  } catch {
    return lenientFrontmatter(data);
  }
}

function lenientFrontmatter(data) {
  const out = {};
  let key = "";
  let block = null;
  const flush = () => {
    if (key !== "" && block !== null) out[key] = block.join("\n").trim();
    key = "";
    block = null;
  };
  for (const line of data.slice(4).split("\n")) {
    if (line === "---") break;
    if (line === "" || line.startsWith(" ") || line.startsWith("\t")) {
      if (block !== null) block.push(line.trim());
      continue;
    }
    flush();
    const colon = line.indexOf(":");
    if (colon < 0) continue;
    const k = line.slice(0, colon).trim();
    const v = line.slice(colon + 1).trim();
    if (["|", ">", "|-", ">-"].includes(v)) {
      key = k;
      block = [];
    } else out[k] = v.replace(/^["']+|["']+$/g, "");
  }
  flush();
  return out;
}

function parseInputs(value) {
  if (!Array.isArray(value)) return [];
  return value
    .map(record)
    .filter((input) => str(input.name) !== "")
    .map((input) => ({
      name: str(input.name),
      label: str(input.label),
      type: str(input.type),
      description: str(input.description),
      placeholder: str(input.placeholder),
      required: input.required === true,
      default: input.default === undefined ? null : input.default,
      options: list(input.options),
    }));
}

function parseStages(value) {
  if (!Array.isArray(value)) return [];
  return value.map(record).map((stage) => ({ id: str(stage.id), atoms: list(stage.atoms), repeat: stage.repeat === true, until: str(stage.until) }));
}

function parsePreview(value) {
  if (value === null || typeof value !== "object" || Array.isArray(value)) return null;
  return { type: str(value.type), entry: str(value.entry), poster: str(value.poster) };
}

/** Reads od.useCase.query, a string or an object by language. */
function parseQuery(useCase) {
  const query = record(useCase).query;
  if (typeof query === "string") return query === "" ? null : { "": query };
  const out = {};
  for (const [lang, text] of Object.entries(record(query))) if (typeof text === "string") out[lang] = text;
  return Object.keys(out).length ? out : null;
}

function applyOpenDesign(plugin, text, has) {
  const m = record(JSON.parse(text));
  if (str(m.name) !== "") plugin.aliases.push(str(m.name));
  for (const field of ["title", "version", "license", "homepage"]) if (str(m[field]) !== "") plugin[field] = str(m[field]);
  // The manifest's one-sentence description reads better in a list than a
  // skill's activation text.
  if (str(m.description) !== "") plugin.description = str(m.description);
  plugin.author = typeof m.author === "string" ? m.author : str(record(m.author).name);
  plugin.tags.push(...list(m.tags));
  const skill = clean(str(record(record(m.compat).agentSkills?.[0]).path));
  if (skill && skill !== "." && has(skill)) plugin.skill_path = skill;
  const od = record(m.od);
  plugin.kind = str(od.kind);
  plugin.task_kind = str(od.taskKind);
  plugin.mode = str(od.mode);
  plugin.scenario = str(od.scenario);
  plugin.platform = str(od.platform);
  plugin.hidden = od.hidden === true;
  plugin.query = parseQuery(od.useCase);
  plugin.inputs = parseInputs(od.inputs);
  plugin.stages = parseStages(record(od.pipeline).stages);
  plugin.capabilities = list(od.capabilities);
  plugin.preview = parsePreview(od.preview);
  const context = record(od.context);
  plugin.craft.push(...list(context.craft));
  for (const skillRef of Array.isArray(context.skills) ? context.skills : []) {
    if (str(record(skillRef).ref) !== "") plugin.skills.push(str(record(skillRef).ref));
  }
  const ds = record(context.designSystem);
  if (str(ds.ref) !== "" && plugin.mode === MODE_DESIGN_SYSTEM) plugin.design_system = str(ds.ref);
}

const ESKISS_FIELDS = new Set([
  "name", "title", "version", "license", "description", "author", "homepage", "mode", "tags", "inputs", "brief",
  "pipeline", "craft", "skills", "design_system", "hidden", "preview",
]);

function applyEskiss(plugin, text) {
  const m = record(parseYaml(text));
  for (const key of Object.keys(m)) if (!ESKISS_FIELDS.has(key)) throw new Error(`champ « ${key} » inconnu`);
  if (str(m.name) !== "") {
    if (plugin.id !== "" && plugin.id !== str(m.name)) plugin.aliases.push(plugin.id);
    plugin.id = str(m.name);
  }
  for (const field of ["title", "version", "license", "description", "author", "homepage", "mode"]) if (str(m[field]) !== "") plugin[field] = str(m[field]);
  if (plugin.kind === "") plugin.kind = "skill";
  plugin.tags.push(...list(m.tags));
  if (Array.isArray(m.inputs)) plugin.inputs = parseInputs(m.inputs);
  if (typeof m.brief === "string") plugin.query = { "": m.brief };
  else if (m.brief !== null && m.brief !== undefined) {
    if (typeof m.brief !== "object" || Array.isArray(m.brief)) throw new Error("brief : une chaîne, ou une langue par clé");
    plugin.query = {};
    for (const [lang, value] of Object.entries(m.brief)) if (typeof value === "string") plugin.query[lang] = value;
  }
  if (Array.isArray(m.pipeline)) plugin.stages = parseStages(m.pipeline);
  plugin.craft.push(...list(m.craft));
  plugin.skills.push(...list(m.skills));
  if (str(m.design_system) !== "") plugin.design_system = str(m.design_system);
  plugin.hidden = plugin.hidden || m.hidden === true;
  if (parsePreview(m.preview)) plugin.preview = parsePreview(m.preview);
}

/** Reads the manifest.json of an OpenDesign design system package. */
function applyPackage(plugin, text) {
  let m;
  try {
    m = record(JSON.parse(text));
  } catch {
    return;
  }
  if (!str(m.schemaVersion).startsWith("od-design-system-project/")) return;
  plugin.mode = MODE_DESIGN_SYSTEM;
  if (str(m.id) !== "") plugin.design_system = str(m.id);
  if (str(m.name) !== "") plugin.title = str(m.name);
  if (str(m.category) !== "") plugin.category = str(m.category);
  // Most bundled packages carry a generated sentence instead of a
  // description; DESIGN.md has a better one.
  if (str(m.description) !== "" && !str(m.description).startsWith("Bundled OpenDesign package")) plugin.description = str(m.description);
  plugin.look = { tokens: "", components: "", pages: [] };
  for (const page of Array.isArray(record(m.preview).pages) ? record(m.preview).pages : []) {
    const path = clean(str(record(page).path));
    if (path && path !== ".") plugin.look.pages.push({ title: str(record(page).title), path });
  }
}

/** Reads the quote OpenDesign puts under the title of a DESIGN.md. */
export function designSummary(text) {
  let category = "";
  let summary = "";
  const lines = text.split("\n");
  for (let i = 0; i < lines.length && i <= 20; i++) {
    const line = lines[i].trim();
    if (!line.startsWith(">")) {
      if (category !== "") break;
      continue;
    }
    const rest = line.slice(1).trim();
    if (rest.startsWith("Category:")) category = rest.slice("Category:".length).trim();
    else if (rest !== "" && summary === "") summary = rest;
  }
  return { category, summary };
}

function titleCase(name) {
  const text = name.replaceAll("-", " ");
  return text === "" ? text : text[0].toUpperCase() + text.slice(1);
}

/** Completes look with the files that show a design system. */
function readLook(look, has, names) {
  look = look ?? { tokens: "", components: "", pages: [] };
  if (has(TOKENS_FILE)) look.tokens = TOKENS_FILE;
  if (has(COMPONENTS_FILE)) look.components = COMPONENTS_FILE;
  const pages = [];
  const seen = new Set();
  const add = (page) => {
    if (!seen.has(page.path) && has(page.path)) {
      seen.add(page.path);
      pages.push(page);
    }
  };
  look.pages.forEach(add);
  for (const name of names.filter((n) => /^preview\/[^/]+\.html$/.test(n)).sort()) add({ title: titleCase(base(name).slice(0, -".html".length)), path: name });
  add({ title: "Kit", path: "system/index.html" });
  add({ title: "Kit (dark)", path: "system/kit.dark.html" });
  look.pages = pages;
  return look.tokens === "" && look.components === "" && pages.length === 0 ? null : look;
}

/**
 * Reads the plugin of a directory. files maps the paths of the directory,
 * relative to it, to their text; names lists every file of the directory.
 * Returns null for a directory with neither SKILL.md nor DESIGN.md, and
 * throws on a manifest that cannot be read.
 */
export function readPlugin(dir, files, names) {
  const has = (path) => names.includes(path);
  const plugin = {
    id: "", aliases: [], title: "", description: "", version: "", license: "", author: "", homepage: "",
    kind: "", mode: "", scenario: "", task_kind: "", platform: "", tags: [], hidden: false, category: "",
    inputs: [], query: null, stages: [], capabilities: [], preview: null, craft: [], skills: [],
    design_system: "", skill_path: "", design_path: "", manifest: "", look: null,
  };
  const skill = files.get(SKILL_FILE);
  if (typeof skill === "string") {
    plugin.skill_path = SKILL_FILE;
    const fm = parseFrontmatter(skill);
    if (str(fm.name) !== "") plugin.id = str(fm.name);
    plugin.description = str(fm.description).trim();
    plugin.craft.push(...list(record(record(fm.od).craft).requires));
  }
  if (has(DESIGN_FILE)) plugin.design_path = DESIGN_FILE;
  if (plugin.skill_path === "" && plugin.design_path === "") return null;
  if (plugin.skill_path === "" && typeof files.get(PACKAGE_MANIFEST) === "string") applyPackage(plugin, files.get(PACKAGE_MANIFEST));
  if (typeof files.get(OPEN_DESIGN_MANIFEST) === "string") {
    try {
      applyOpenDesign(plugin, files.get(OPEN_DESIGN_MANIFEST), has);
    } catch (err) {
      throw new Error(`${OPEN_DESIGN_MANIFEST} : ${err.message}`);
    }
    plugin.manifest = OPEN_DESIGN_MANIFEST;
  }
  // eskiss.yaml wins over open-design.json when both are there.
  if (typeof files.get(ESKISS_MANIFEST) === "string") {
    try {
      applyEskiss(plugin, files.get(ESKISS_MANIFEST));
    } catch (err) {
      throw new Error(`${ESKISS_MANIFEST} : ${err.message}`);
    }
    plugin.manifest = ESKISS_MANIFEST;
  }

  const name = dir === "." || dir === "" ? "" : base(dir);
  if (plugin.design_path !== "" && plugin.skill_path === "" && plugin.mode === "") plugin.mode = MODE_DESIGN_SYSTEM;
  if (plugin.mode === MODE_DESIGN_SYSTEM) {
    if (plugin.design_system === "") plugin.design_system = name;
    plugin.id = plugin.design_system;
    const { category, summary } = designSummary(files.get(DESIGN_FILE) ?? "");
    if (category !== "") plugin.category = category;
    if (plugin.description === "") plugin.description = summary;
    // Without a manifest, the title of DESIGN.md names it, less the
    // "Design System Inspired by" OpenDesign puts before some.
    const heading = /^#\s+(.+)$/m.exec(files.get(DESIGN_FILE) ?? "")?.[1].trim() ?? "";
    if (plugin.title === "" && heading !== "") plugin.title = heading.replace(/^design system (inspired by|for)\s+/i, "");
    plugin.look = readLook(plugin.look, has, names);
  }
  if (plugin.id === "") plugin.id = name;
  if (plugin.title === "") plugin.title = plugin.id;
  plugin.aliases = unique([...plugin.aliases, name]).filter((alias) => alias !== plugin.id);
  plugin.craft = unique(plugin.craft);
  plugin.skills = unique(plugin.skills);
  plugin.tags = unique(plugin.tags);
  return plugin;
}

export const isDesignSystem = (plugin) => plugin.mode === MODE_DESIGN_SYSTEM;

/** The brief template in lang, then in English, then in any language. */
export function briefOf(plugin, lang) {
  const query = plugin.query;
  if (!query || Object.keys(query).length === 0) return "";
  const short = /[-_]/.test(lang) ? lang.split(/[-_]/)[0] : lang;
  for (const l of [lang, short, "", "en"]) if (query[l]) return query[l];
  return query[Object.keys(query).sort()[0]];
}

/** Every atom of the pipeline, in order, without repeats. */
export function atomsOf(plugin) {
  return unique(plugin.stages.flatMap((stage) => stage.atoms));
}

// What each step of a pipeline tells the agent, in a workspace of
// lightness: the files are those of the workspace, and the preview is the
// one of the file panel.
export const ATOMS = {
  "discovery-question-form": "Before writing anything, ask the user the questions that frame the work, all at once, in the conversation. Skip the ones the request already answers.",
  "direction-picker": "Propose two or three distinct visual directions in a few lines each and let the user choose before building.",
  "todo-write": "Keep a list of the steps and update it as you go.",
  "file-write": "Write the deliverable's files at the root of the workspace, not under .design/.",
  "live-artifact": "Once the first version exists, tell the user to open index.html from the file list: its preview reloads by itself when files change.",
  "critique-theater": "Critique the result against the craft rules, score it out of 5, then fix what the critique found.",
  "patch-edit": "Change existing files with small targeted edits rather than rewriting them whole.",
  "diff-review": "Summarize what changed since the previous version.",
  "file-read": "Read the workspace's existing files before changing them.",
  "design-extract": "Extract the design tokens (colours, typography, spacing, radii) from the source the user gives.",
  "token-map": "Map the extracted tokens onto the design system and write them to tokens.css.",
  handoff: "Finish with a handoff note: the files, the choices made, the known limits.",
  "build-test": "Check that the links and the assets of the page resolve to files of the workspace.",
  "code-import": "Read the code the user points to and reproduce its structure before restyling it.",
  "rewrite-plan": "Write a short plan of the rewrite and have the user confirm it before changing files.",
};

const MEDIA_ATOMS = new Set(["image-generate", "video-generate", "media-image", "media-video", "media-audio"]);

const UNSUPPORTED_MODES = { image: "generates images", video: "generates video", audio: "generates audio", hyperframes: "renders motion compositions" };

/** Tells whether the plugin can be used, and why not. */
export function support(plugin) {
  if (plugin.kind === "atom") return [false, "an atom: a step other plugins use, not a plugin on its own"];
  if (isDesignSystem(plugin)) return [true, ""];
  if (plugin.skill_path === "") return [false, "no SKILL.md"];
  if (Object.hasOwn(UNSUPPORTED_MODES, plugin.mode)) return [false, `mode ${plugin.mode} ${UNSUPPORTED_MODES[plugin.mode]}, which is not available here`];
  const atoms = atomsOf(plugin);
  const media = atoms.filter((atom) => MEDIA_ATOMS.has(atom));
  if (media.length) return [false, `needs media generation (${media.join(", ")})`];
  const unknown = atoms.filter((atom) => !Object.hasOwn(ATOMS, atom));
  if (unknown.length) return [false, `uses steps that are not known here (${unknown.join(", ")})`];
  const connector = plugin.capabilities.find((c) => c === "connector" || c.startsWith("connector:"));
  if (connector) return [false, `needs a connector (${connector})`];
  return [true, ""];
}
