// Turns a plugin and its context (design system, craft rules, steps,
// skills it builds on, frames) into the brief the agent reads, and writes
// the files the brief points to under .design/ in the workspace. Ported
// from eskiss (internal/compose).
import { ATOMS, atomsOf, briefOf, isDesignSystem, join } from "./plugin.js";

/** The directory the extension owns in a workspace. */
export const DIR = ".design";
export const BRIEF_FILE = "BRIEF.md";
/** Records what was written, to tell these files from the user's changes. */
export const MANIFEST_FILE = "manifest.json";
/** Holds the design system chosen for the workspace. */
export const SETTINGS_FILE = "settings.json";
/** Disables the design system, the one of the workspace included. */
export const NO_DESIGN_SYSTEM = "none";

/** Bounds of what one use writes into the workspace. */
export const LIMITS = { files: 300, chars: 6 << 20, fileChars: 512 << 10 };

const unique = (values) => [...new Set(values.map((value) => String(value).trim()).filter(Boolean))];

/** A short digest of a text: enough to tell that a file changed. */
export function digest(text) {
  let h1 = 0xdeadbeef;
  let h2 = 0x41c6ce57;
  for (let i = 0; i < text.length; i++) {
    const c = text.charCodeAt(i);
    h1 = Math.imul(h1 ^ c, 2654435761);
    h2 = Math.imul(h2 ^ c, 1597334677);
  }
  h1 = Math.imul(h1 ^ (h1 >>> 16), 2246822507) ^ Math.imul(h2 ^ (h2 >>> 13), 3266489909);
  h2 = Math.imul(h2 ^ (h2 >>> 16), 2246822507) ^ Math.imul(h1 ^ (h1 >>> 13), 3266489909);
  return (h2 >>> 0).toString(16).padStart(8, "0") + (h1 >>> 0).toString(16).padStart(8, "0");
}

// The host has no code of its own for a file that is not there: it passes
// the message of the file system on.
const notFound = (err) => err?.code === "not_found" || /does not exist|no such file|n'existe pas/i.test(String(err?.message ?? ""));

/** Reads a file of the workspace; null when it does not exist. */
async function readOptional(workspace, path) {
  try {
    return await workspace.read(path);
  } catch (err) {
    if (notFound(err)) return null;
    throw err;
  }
}

/**
 * Writes a file of the workspace. The host refuses to replace a file that
 * was not read in its current version: on a refusal, read it and try again.
 */
async function writeFile(workspace, path, content) {
  try {
    await workspace.write(path, content);
  } catch (err) {
    let found;
    try {
      found = await readOptional(workspace, path);
    } catch {
      throw err;
    }
    if (found === null) throw err;
    await workspace.write(path, content);
  }
}

/** The design system chosen for the workspace, "" when there is none. */
export async function readSettings(workspace) {
  const text = await readOptional(workspace, `${DIR}/${SETTINGS_FILE}`);
  if (text === null) return { design_system: "" };
  try {
    const settings = JSON.parse(text);
    return { design_system: typeof settings?.design_system === "string" ? settings.design_system : "" };
  } catch {
    return { design_system: "" };
  }
}

export async function writeSettings(workspace, settings) {
  await writeFile(workspace, `${DIR}/${SETTINGS_FILE}`, JSON.stringify({ design_system: settings.design_system ?? "" }, null, 2) + "\n");
}

/**
 * Resolves everything the brief needs. opts is { designSystem,
 * defaultDesignSystem, craft, inputs, brief, lang, force }.
 */
export async function prepare(catalog, sources, entry, opts = {}) {
  if (isDesignSystem(entry)) throw new Error(`${entry.id} is a design system: pass it as design_system with another plugin`);
  if (!entry.supported) throw new Error(`${entry.id} cannot be used here: ${entry.unsupported_reason}`);
  const inputs = opts.inputs ?? {};
  const plan = { entry, ds: null, craft: [], items: [], result: { plugin: entry.id, source: entry.source, design_system: "", craft: [], brief: "", missing_inputs: [], warnings: [], files: [] } };
  plan.items.push({ source: entry.source, src: entry.path, dst: "plugin", dir: true });

  const asked = opts.designSystem || entry.design_system;
  const id = asked || opts.defaultDesignSystem || "";
  if (id !== "" && id !== NO_DESIGN_SYSTEM) {
    try {
      const ds = catalog.designSystem(id, entry.source);
      plan.ds = ds;
      plan.result.design_system = ds.id;
      plan.items.push({ source: ds.source, src: join(ds.path, ds.design_path), dst: "design-system/DESIGN.md", dir: false });
      if (ds.look?.tokens) plan.items.push({ source: ds.source, src: join(ds.path, ds.look.tokens), dst: "design-system/tokens.css", dir: false });
    } catch (err) {
      // The one chosen for the workspace is gone: say so, but go on.
      if (asked) throw err;
      plan.result.warnings.push(`design system of the workspace: ${err.message}`);
    }
  }

  for (const slug of unique([...(opts.defaultCraft ?? []), ...entry.craft, ...(opts.craft ?? [])])) {
    const found = catalog.craft(slug, entry.source);
    if (!found) {
      plan.result.warnings.push(`craft rule "${slug}" not found in any collection`);
      continue;
    }
    plan.craft.push(slug);
    plan.items.push({ source: found.source, src: found.path, dst: `craft/${slug}.md`, dir: false });
  }
  plan.result.craft = plan.craft;

  for (const atom of atomsOf(entry)) {
    const found = catalog.atom(atom, entry.source);
    if (found) plan.items.push({ source: found.source, src: found.path, dst: `atoms/${atom}`, dir: true });
  }
  for (const skill of entry.skills) {
    const found = catalog.skill(skill, entry.source);
    if (!found) {
      plan.result.warnings.push(`skill "${skill}" the plugin builds on is not in any collection`);
      continue;
    }
    plan.items.push({ source: found.source, src: found.path, dst: `skills/${skill}`, dir: true });
  }

  // The plugin works with device frames: its mode lays out screens or
  // slides, or its SKILL.md mentions OpenDesign's .od-frames directory.
  let frames = entry.mode === "prototype" || entry.mode === "deck";
  if (!frames && entry.skill_path !== "") {
    const path = join(entry.path, entry.skill_path);
    frames = ((await sources.get(entry.source).read([path])).get(path) ?? "").includes(".od-frames");
  }
  if (frames) {
    const found = catalog.frames(entry.source);
    if (found) plan.items.push({ source: found.source, src: found.path, dst: "frames", dir: true });
  }

  for (const input of entry.inputs) {
    if (!(input.name in inputs) && input.required && input.default === null) plan.result.missing_inputs.push(input.name);
  }
  for (const name of Object.keys(inputs)) {
    if (!entry.inputs.some((input) => input.name === name)) plan.result.warnings.push(`input "${name}" is not one the plugin takes`);
  }
  return plan;
}

const has = (plan, dst) => plan.items.some((item) => item.dst === dst);

const label = (input) => (input.label !== "" && input.label !== input.name ? `${input.label} (${input.name})` : input.name);

function describeInput(inputs, name) {
  const input = inputs.find((candidate) => candidate.name === name);
  if (!input) return name;
  let out = label(input);
  if (input.description !== "") out += `, ${input.description}`;
  if (input.options.length) out += ` (one of: ${input.options.join(", ")})`;
  return out;
}

/** Replaces {{name}} with the value of the input, or its default. */
export function fill(template, inputs, values) {
  return template.replace(/\{\{\s*([A-Za-z0-9_.-]+)\s*\}\}/g, (match, name) => {
    if (name in values) return String(values[name]);
    const input = inputs.find((candidate) => candidate.name === name);
    return input && input.default !== null ? String(input.default) : match;
  });
}

/**
 * Writes the brief. It stays short and points to files rather than copying
 * them: the agent reads what a step needs when it needs it.
 */
export function render(plan, opts = {}) {
  const e = plan.entry;
  const inputs = opts.inputs ?? {};
  const code = (dst) => "`" + DIR + "/" + dst + "`";
  const out = [];
  const w = (text) => out.push(text);

  w(`# Design brief\n\nPlugin: ${e.id}, ${e.title} (collection ${e.source})${e.license !== "" ? `, licence ${e.license}` : ""}.\n\n`);

  w("## Request\n\n");
  const request = (opts.brief ?? "").trim();
  if (request !== "") w(`${request}\n\n`);
  const template = briefOf(e, opts.lang ?? "en");
  if (template !== "") w(`${request !== "" ? "What the plugin is for: " : ""}${fill(template, e.inputs, inputs).trim()}\n\n`);
  else if (request === "") w("The user has not described the request yet: ask them what they want before starting.\n\n");
  const given = e.inputs.filter((input) => input.name in inputs).map((input) => `- ${label(input)}: ${inputs[input.name]}\n`);
  if (given.length) w(`Inputs:\n${given.join("")}\n`);
  if (plan.result.missing_inputs.length) w(`Ask the user for:\n${plan.result.missing_inputs.map((name) => `- ${describeInput(e.inputs, name)}\n`).join("")}\n`);

  w("## Method\n\n");
  w(`Follow ${code("plugin/" + e.skill_path)}. Read the other files of ${code("plugin")} only when a step asks for them.\n`);
  for (const skill of e.skills) if (has(plan, `skills/${skill}`)) w(`It builds on the ${skill} skill: ${code(`skills/${skill}/SKILL.md`)}.\n`);
  w("\n");

  if (plan.ds || plan.craft.length || has(plan, "frames")) {
    w("## Context\n\n");
    if (plan.ds) {
      w(`- Design system ${plan.ds.id}: ${code("design-system/DESIGN.md")}. Its tokens (colours, type, spacing) win over your own choices.\n`);
      if (has(plan, "design-system/tokens.css")) {
        w(`  The same tokens as CSS custom properties: ${code("design-system/tokens.css")}. Copy its \`:root\` block into your page and use the variables.\n`);
      }
    }
    if (plan.craft.length) w(`- Craft rules: ${plan.craft.map((slug) => code(`craft/${slug}.md`)).join(", ")}.\n`);
    if (has(plan, "frames")) w(`- Device frames and layout.css: ${code("frames")}. Where the skill mentions \`.od-frames/\`, use this directory instead.\n`);
    w("\n");
  }

  w("## Steps\n\n");
  const stages = e.stages.length ? e.stages : [{ id: "generate", atoms: ["file-write", "live-artifact"], repeat: false, until: "" }];
  stages.forEach((stage, i) => {
    w(`${i + 1}. ${stage.id !== "" ? stage.id : `step ${i + 1}`}`);
    if (stage.repeat) w(` (repeat until \`${stage.until !== "" ? stage.until : "the result is good enough"}\`, three passes at most)`);
    w("\n");
    for (const atom of stage.atoms) {
      w(`   - ${atom}: ${Object.hasOwn(ATOMS, atom) ? ATOMS[atom] : ""}`);
      if (has(plan, `atoms/${atom}`)) w(` See ${code(`atoms/${atom}/SKILL.md`)}.`);
      w("\n");
    }
  });
  w("\n");

  w("## Deliverable\n\n");
  w(`Write the files at the root of the workspace, never under \`${DIR}/\`. The entry point is \`index.html\``);
  if (e.mode === "deck") w(", a slide deck navigable with the arrow keys");
  else if (e.mode === "live-artifact") w(", a self-contained live page (dashboard, report, calculator)");
  w(".\n");
  w("The preview of the workspace has no network. Load nothing from a CDN or another site: no remote font, script, stylesheet or image. Write styles and scripts in the page or as files of the workspace, use system font stacks, and draw images as inline SVG.\n");
  w("Once `index.html` exists, tell the user to open it from the file list: its preview reloads by itself after each change.\n");
  w("Talk to the user in their language.\n");
  return out.join("");
}

/** The files to copy for a plan: [{ source, path, dst }], most useful first. */
function staged(plan, sources) {
  const hidden = (path) => path.split("/").some((part) => part === ".git" || part === "node_modules");
  const files = [];
  for (const item of plan.items) {
    if (!item.dir) {
      files.push({ source: item.source, path: item.src, dst: item.dst, size: 0 });
      continue;
    }
    const prefix = item.src === "." ? "" : item.src + "/";
    const inside = sources.get(item.source).files.filter((file) => file.path.startsWith(prefix) && !hidden(file.path.slice(prefix.length)));
    // What the method reads first comes first: when the bound of a use is
    // reached, the examples are what is left out.
    const rank = (path) => (/(^|\/)(examples?|preview|evals|assets)\//.test(path) ? 1 : 0);
    inside.sort((a, b) => rank(a.path.slice(prefix.length)) - rank(b.path.slice(prefix.length)) || (a.path < b.path ? -1 : 1));
    for (const file of inside) files.push({ source: item.source, path: file.path, dst: `${item.dst}/${file.path.slice(prefix.length)}`, size: file.size });
  }
  return files;
}

/**
 * Refuses to replace a file of .design/ the user changed since it was
 * written. Reading them also lets the host accept that they be replaced.
 */
export async function checkOwned(workspace, force) {
  const text = await readOptional(workspace, `${DIR}/${MANIFEST_FILE}`);
  if (text === null) return [];
  let previous;
  try {
    previous = JSON.parse(text);
  } catch {
    return [];
  }
  const owned = previous?.files && typeof previous.files === "object" ? previous.files : {};
  const changed = [];
  for (const [path, want] of Object.entries(owned)) {
    const got = await readOptional(workspace, `${DIR}/${path}`);
    if (got !== null && digest(got) !== want) changed.push(path);
  }
  if (changed.length && !force) {
    throw new Error(`files of ${DIR}/ changed since they were written: ${changed.sort().join(", ")}. Call again with force: true to replace them.`);
  }
  return Object.keys(owned);
}

/**
 * Writes the plugin and its context under .design/ in the workspace, with
 * BRIEF.md. workspace is { read(path), write(path, content) }.
 */
export async function use(catalog, sources, workspace, entry, opts = {}) {
  const plan = await prepare(catalog, sources, entry, opts);
  const previous = await checkOwned(workspace, opts.force === true);
  plan.result.brief = render(plan, opts);

  const files = staged(plan, sources);
  const bySource = new Map();
  for (const file of files) {
    if (!bySource.has(file.source)) bySource.set(file.source, []);
    bySource.get(file.source).push(file.path);
  }
  const texts = new Map();
  for (const [source, paths] of bySource) {
    // Past the bound of a file, it is not worth the request.
    const sizes = new Map(sources.get(source).files.map((file) => [file.path, file.size]));
    texts.set(source, await sources.get(source).read(paths.filter((path) => (sizes.get(path) ?? 0) <= LIMITS.fileChars * 4)));
  }

  const manifest = { plugin: entry.id, source: entry.source, design_system: plan.result.design_system, craft: plan.craft, files: {} };
  // Everything is chosen before anything is written: a use that fails
  // leaves .design/ as it was.
  const writes = [];
  let total = 0;
  let skipped = 0;
  let left = 0;
  for (const file of files) {
    const text = texts.get(file.source).get(file.path);
    if (typeof text !== "string" || text.length > LIMITS.fileChars) {
      skipped++;
      continue;
    }
    if (Object.keys(manifest.files).length >= LIMITS.files || total + text.length > LIMITS.chars) {
      left++;
      continue;
    }
    total += text.length;
    writes.push([file.dst, text]);
    manifest.files[file.dst] = digest(text);
  }
  if (skipped) plan.result.warnings.push(`${skipped} file(s) left out: images, fonts and other files that are not text, or text past ${LIMITS.fileChars >> 10} KiB`);
  if (left) plan.result.warnings.push(`${left} file(s) left out: the plugin and its context exceed what one use writes (${LIMITS.files} files, ${LIMITS.chars >> 20} MiB)`);
  if (!(`plugin/${entry.skill_path}` in manifest.files)) throw new Error(`the method of ${entry.id} (${entry.skill_path}) could not be read from its collection`);
  plan.result.files = await writeOut(workspace, previous, manifest, writes, plan.result.brief, plan.result.warnings);
  return plan.result;
}

/**
 * Writes what a use chose, then its brief and its manifest, and returns the
 * paths written. manifest.files already holds the digests of writes.
 */
export async function writeOut(workspace, previous, manifest, writes, brief, warnings) {
  for (const [dst, text] of writes) await writeFile(workspace, `${DIR}/${dst}`, text);

  // An extension deletes no file: what an earlier use wrote and this one
  // did not replace stays, and the agent is told to leave it.
  const stale = previous.filter((path) => !Object.hasOwn(manifest.files, path) && path !== BRIEF_FILE).sort();
  if (stale.length) {
    const named = stale.slice(0, 20).map((path) => `${DIR}/${path}`).join(", ");
    warnings.push(`${stale.length} file(s) of an earlier use are still under ${DIR}/ and are not part of this brief, do not read them: ${named}${stale.length > 20 ? ", …" : ""}`);
  }

  await writeFile(workspace, `${DIR}/${BRIEF_FILE}`, brief);
  manifest.files[BRIEF_FILE] = digest(brief);
  await writeFile(workspace, `${DIR}/${MANIFEST_FILE}`, JSON.stringify(manifest, null, 2) + "\n");
  return Object.keys(manifest.files).sort().map((path) => `${DIR}/${path}`);
}
