// Scans a design collection into an index of its plugins, design systems,
// craft rules and shared files, and answers the questions the tools ask of
// all the collections together. Ported from eskiss (internal/catalog).
import { parseYaml } from "./yaml.js";
import { DESIGN_FILE, PLUGIN_FILES, SKILL_FILE, base, clean, isDesignSystem, join, readPlugin, support } from "./plugin.js";

export const INDEX_FILE = "eskiss-index.yaml";
/** The source of the design systems the workspace holds, under design-systems/. */
export const WORKSPACE = "workspace";

const hiddenPart = (path) => path.split("/").some((part) => part === "node_modules" || part.startsWith("."));

/** The directories of a listing: every ancestor of every file. */
function directories(paths) {
  const dirs = new Set();
  for (const path of paths) {
    let at = path.lastIndexOf("/");
    while (at > 0) {
      const dir = path.slice(0, at);
      if (dirs.has(dir)) break;
      dirs.add(dir);
      at = dir.lastIndexOf("/");
    }
  }
  return dirs;
}

/** The directories that match patterns whose segments are names or "*". */
function globDirs(dirs, ...patterns) {
  const out = [];
  for (const pattern of patterns) {
    const want = pattern.split("/");
    const matches = [...dirs].filter((dir) => {
      const got = dir.split("/");
      return got.length === want.length && want.every((segment, i) => segment === "*" || segment === got[i]);
    });
    // The matches of one pattern are sorted; the patterns keep their order,
    // so an earlier pattern wins when design systems are merged.
    out.push(...matches.sort());
  }
  return out;
}

/** A SKILL.md at the root makes the collection one plugin; else an index lists them; else they are found three levels deep. */
function discover(paths, index) {
  if (paths.includes(SKILL_FILE)) return ["."];
  if (typeof index === "string") {
    const listed = parseYaml(index)?.plugins;
    return (Array.isArray(listed) ? listed : []).map((path) => {
      const dir = clean(path);
      if (dir === null) throw new Error(`${INDEX_FILE} : « ${path} » sort de la collection`);
      return dir;
    });
  }
  const dirs = new Set();
  for (const path of paths) {
    const name = base(path);
    if (name !== SKILL_FILE && name !== DESIGN_FILE) continue;
    const dir = path.slice(0, Math.max(0, path.lastIndexOf("/")));
    if (dir === "" || hiddenPart(dir) || dir.split("/").length > 3 || dir.startsWith("skills/")) continue;
    dirs.add(dir);
  }
  return [...dirs].sort();
}

/** Keeps one entry per design system: the first read, completed with what the others declare. */
function mergeDesignSystems(entries) {
  const first = new Map();
  const out = [];
  for (const entry of entries) {
    if (!isDesignSystem(entry)) {
      out.push(entry);
      continue;
    }
    const kept = first.get(entry.id);
    if (!kept) {
      first.set(entry.id, entry);
      out.push(entry);
      continue;
    }
    for (const field of ["license", "version", "author"]) if (kept[field] === "") kept[field] = entry[field];
    if (!kept.look) kept.look = entry.look;
    kept.tags = [...new Set([...kept.tags, ...entry.tags])];
    kept.aliases = [...new Set([...kept.aliases, ...entry.aliases])].filter((alias) => alias !== kept.id);
  }
  return out;
}

function firstHeading(text, fallback) {
  for (const line of (text ?? "").split("\n")) if (line.startsWith("# ")) return line.slice(2).trim();
  return fallback;
}

/**
 * Scans a collection. source is { key, name, files: [{ path, size }],
 * read(paths) → Map(path → text | null) }: read gives null for a file that
 * is missing, too large or not text.
 */
export async function scan(source) {
  const paths = source.files.map((file) => file.path);
  const known = new Set(paths);
  const dirs = directories(paths);
  const index = { source: source.key, name: source.name, plugins: [], craft: [], frames: "", atoms: {}, skills: {}, problems: [] };

  const openDesign = paths.some((path) => path.startsWith("plugins/_official/"));
  let candidates;
  if (openDesign) {
    // design-systems/ holds the full design system packages (tokens,
    // components, preview pages); plugins/_official/design-systems holds a
    // plugin wrapper of each with DESIGN.md only.
    candidates = globDirs(dirs, "design-systems/*", "plugins/_official/*/*", "plugins/community/*");
    index.frames = dirs.has("assets/frames") ? "assets/frames" : "";
  } else {
    const listed = known.has(INDEX_FILE) && !known.has(SKILL_FILE) ? (await source.read([INDEX_FILE])).get(INDEX_FILE) : undefined;
    candidates = discover(paths, listed);
    index.frames = dirs.has("frames") ? "frames" : "";
  }
  for (const dir of globDirs(dirs, "skills/*")) index.skills[base(dir)] = dir;

  const craft = paths.filter((path) => /^craft\/[^/]+\.md$/.test(path) && base(path).slice(0, -3) !== base(path).slice(0, -3).toUpperCase());
  const wanted = [...craft];
  for (const dir of candidates) for (const name of PLUGIN_FILES) if (known.has(join(dir, name))) wanted.push(join(dir, name));
  const texts = await source.read(wanted);

  for (const path of craft.sort()) {
    const slug = base(path).slice(0, -3);
    index.craft.push({ slug, title: firstHeading(texts.get(path), slug), path });
  }

  for (const dir of candidates) {
    const prefix = dir === "." ? "" : dir + "/";
    const names = paths.filter((path) => path.startsWith(prefix)).map((path) => path.slice(prefix.length));
    const files = new Map(PLUGIN_FILES.map((name) => [name, texts.get(join(dir, name))]));
    let plugin;
    try {
      plugin = readPlugin(dir, files, names);
    } catch (err) {
      index.problems.push(`${dir} : ${err.message}`);
      continue;
    }
    if (!plugin) continue;
    if (plugin.kind === "atom") {
      if (plugin.skill_path !== "") index.atoms[plugin.id] = dir;
      continue;
    }
    const [supported, why] = support(plugin);
    index.plugins.push({ ...plugin, source: source.key, path: dir, supported, unsupported_reason: why });
  }
  index.plugins = mergeDesignSystems(index.plugins).sort((a, b) => (a.id < b.id ? -1 : a.id > b.id ? 1 : 0));
  return index;
}

export class NotFoundError extends Error {
  constructor(what, name, similar) {
    super(similar.length ? `no ${what} "${name}" (did you mean ${similar.join(", ")}?)` : `no ${what} "${name}" (design_search lists them)`);
    this.name = "NotFoundError";
  }
}

export const kindOf = (entry) => (isDesignSystem(entry) ? "design-system" : entry.kind === "" ? "skill" : entry.kind);

function matchScore(entry, term) {
  if (entry.id === term) return 8;
  if (entry.id.toLowerCase().includes(term)) return 5;
  if (entry.title.toLowerCase().includes(term)) return 4;
  if (entry.tags.some((tag) => tag.toLowerCase().includes(term))) return 3;
  if (entry.scenario.toLowerCase().includes(term)) return 2;
  if (entry.description.toLowerCase().includes(term)) return 1;
  return 0;
}

/** The indexes of every design collection, as one catalogue. */
export class Catalog {
  constructor(indexes) {
    this.indexes = indexes;
  }

  index(source) {
    return this.indexes.find((index) => index.source === source) ?? null;
  }

  entries() {
    return this.indexes.flatMap((index) => index.plugins);
  }

  /**
   * Returns the entry named: its id, an alias, or "collection/id". Throws
   * when nothing or several things answer to the name.
   */
  find(name, keep = () => true, what = "plugin") {
    let source = "";
    let id = name;
    const slash = name.indexOf("/");
    if (slash > 0 && this.index(name.slice(0, slash))) {
      source = name.slice(0, slash);
      id = name.slice(slash + 1);
    }
    const byID = [];
    const byAlias = [];
    for (const entry of this.entries()) {
      if ((source !== "" && entry.source !== source) || !keep(entry)) continue;
      if (entry.id === id) byID.push(entry);
      else if (entry.aliases.some((alias) => alias === id || alias === name)) byAlias.push(entry);
    }
    let matches = byID.length ? byID : byAlias;
    // A design system and a plugin may share a name: the plugin is meant.
    if (matches.length > 1) {
      const plugins = matches.filter((entry) => !isDesignSystem(entry));
      if (plugins.length === 1) matches = plugins;
    }
    if (matches.length === 1) return matches[0];
    if (matches.length === 0) {
      const similar = this.entries()
        .filter((entry) => keep(entry) && (entry.id.includes(id) || id.includes(entry.id)))
        .slice(0, 5)
        .map((entry) => entry.id);
      throw new NotFoundError(what, name, similar);
    }
    throw new Error(`"${name}" matches several ${what}s, name one with its collection: ${matches.map((entry) => `${entry.source}/${entry.id}`).join(", ")}`);
  }

  /** The entries that match a filter, best first. */
  search({ query = "", mode = "", kind = "", tag = "", source = "", all = false } = {}) {
    const terms = query.toLowerCase().split(/\s+/).filter(Boolean);
    const hits = [];
    for (const entry of this.entries()) {
      if (!all && (!entry.supported || entry.hidden)) continue;
      if (source !== "" && entry.source !== source) continue;
      if (mode !== "" && entry.mode !== mode) continue;
      if (kind !== "" && kindOf(entry) !== kind) continue;
      if (tag !== "" && !entry.tags.includes(tag)) continue;
      let score = 1;
      for (const term of terms) {
        const s = matchScore(entry, term);
        if (s === 0) {
          score = 0;
          break;
        }
        score += s;
      }
      if (score > 0) hits.push({ entry, score });
    }
    // Array.prototype.sort is stable: equal scores keep the order of ids.
    return hits.sort((a, b) => b.score - a.score).map((hit) => hit.entry);
  }

  designSystem(id, prefer = "") {
    // The design systems of the workspace come first: they are the user's.
    for (const source of id.includes("/") ? [] : [WORKSPACE, prefer]) {
      if (source === "" || !this.index(source)) continue;
      try {
        return this.find(`${source}/${id}`, isDesignSystem, "design system");
      } catch {
        // Not there: look further.
      }
    }
    return this.find(id, isDesignSystem, "design system");
  }

  /** Looks in the preferred collection first; returns { source, path } or null. */
  #lookup(prefer, get) {
    const order = [...this.indexes.filter((index) => index.source === prefer), ...this.indexes.filter((index) => index.source !== prefer)];
    for (const index of order) {
      const path = get(index);
      if (path) return { source: index.source, path };
    }
    return null;
  }

  craft(slug, prefer) {
    return this.#lookup(prefer, (index) => index.craft.find((rule) => rule.slug === slug)?.path ?? "");
  }

  atom(name, prefer) {
    return this.#lookup(prefer, (index) => index.atoms[name] ?? "");
  }

  skill(id, prefer) {
    return this.#lookup(prefer, (index) => index.skills[id] ?? "");
  }

  frames(prefer) {
    return this.#lookup(prefer, (index) => index.frames);
  }
}
