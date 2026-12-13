// Memory files and their ranking, without any DOM: the tool, the panel and
// the Node tests share this module.
//
// MEMORY.md is the index, one line per memory:
//   - [Title](memory/<name>.md) — hook
// memory/<name>.md starts with a minimal YAML header (name, description,
// type) followed by the text of the memory.

export const TYPES = ["user", "feedback", "project", "reference"];

/** Bounds of what recall returns. */
export const LIMITS = {
  /** Characters of one memory body in the result. */
  body: 6000,
  /** Characters of the whole result. */
  total: 24000,
  /** Memory files read at most. */
  files: 200,
};

const MEMORY_PATH = /^memory\/[^/]+\.md$/i;

// ---- Text ----------------------------------------------------------------

// Words that say nothing about a memory, in English and in French, already
// folded (lower case, no accent).
const STOP = new Set(
  (
    "a an and are as at be but by do does for from has have he her his how i if in into is it its me my no not of on or our she so that the their them then there these they this to was we were what when where which who why will with you your " +
    "au aux avec ce ces cet cette dans de des du elle elles en est et eux il ils je la le les leur leurs lui ma mais me meme mes moi mon ne nos notre nous on ou par pas pour qu que qui sa sans se ses son sont sur ta te tes toi ton tu un une vos votre vous y ete etre"
  ).split(" "),
);

/** Lower case, without accents: "Préféré" and "prefere" fold alike. */
export function fold(text) {
  return String(text).normalize("NFD").replace(/\p{M}+/gu, "").toLowerCase();
}

/**
 * The search terms of a text. Splits on anything that is not a letter or a
 * digit (so an elision like "l'agent" gives "agent"), drops stop words and
 * one letter words, and strips a plural s then a final e, so that "tables",
 * "table" and "tabl" meet, and "classes" meets "class".
 * @param {string} text
 * @returns {string[]}
 */
export function tokenize(text) {
  const terms = [];
  for (let word of fold(text).split(/[^\p{L}\p{N}]+/u)) {
    if (word.length < 2 || STOP.has(word)) continue;
    if (word.length > 3 && word.endsWith("s") && !word.endsWith("ss")) word = word.slice(0, -1);
    if (word.length > 4 && word.endsWith("e")) word = word.slice(0, -1);
    terms.push(word);
  }
  return terms;
}

// ---- Files ---------------------------------------------------------------

function unquote(value) {
  const v = value.trim();
  if (v.length >= 2 && ((v.startsWith('"') && v.endsWith('"')) || (v.startsWith("'") && v.endsWith("'")))) return v.slice(1, -1);
  return v;
}

function basename(path) {
  return path.replace(/^.*\//, "").replace(/\.md$/i, "");
}

/**
 * Reads a memory file: its header when there is one, and its text.
 * @param {string} path
 * @param {string} text
 */
export function parseMemory(path, text) {
  const source = String(text).replace(/^﻿/, "").replace(/\r\n?/g, "\n");
  /** @type {Record<string, string>} */
  const header = {};
  let body = source;
  let hasHeader = false;
  const match = /^---[ \t]*\n([\s\S]*?)\n---[ \t]*(?:\n|$)/.exec(source);
  if (match) {
    hasHeader = true;
    body = source.slice(match[0].length);
    for (const line of match[1].split("\n")) {
      const pair = /^([A-Za-z_][\w-]*)\s*:\s*(.*)$/.exec(line);
      if (pair) header[pair[1].toLowerCase()] = unquote(pair[2]);
    }
  }
  body = body.trim();
  const heading = /^#\s+(.+)$/m.exec(body);
  const type = (header.type ?? "").toLowerCase();
  return {
    path,
    name: header.name || (heading ? heading[1].trim() : "") || basename(path),
    description: header.description ?? "",
    type: TYPES.includes(type) ? type : null,
    body,
    hasHeader,
    /** True when the header gives the name. */
    named: !!header.name,
  };
}

/**
 * Reads the index: the lines "- [Title](memory/x.md) — hook".
 * @param {string} text
 * @returns {{ title: string, path: string, hook: string }[]}
 */
export function parseIndex(text) {
  const entries = [];
  for (const line of String(text).replace(/\r\n?/g, "\n").split("\n")) {
    const m = /^\s*[-*+]\s*\[([^\]]+)\]\(\s*<?([^)\s>]+)>?\s*\)\s*(?:[—–:-]+\s*(.*))?$/.exec(line);
    if (!m) continue;
    let path = m[2].replace(/^\.\//, "").replace(/^\//, "");
    try {
      path = decodeURIComponent(path);
    } catch {
      // Keep the path as written.
    }
    entries.push({ title: m[1].trim(), path, hook: (m[3] ?? "").trim() });
  }
  return entries;
}

/**
 * Loads the memory of the workspace through the file API of the SDK (or any
 * object with the same read and list). Nothing is written.
 * @param {{ read(path: string): Promise<string>, list(path?: string): Promise<{ name: string, dir: boolean }[]> }} files
 */
export async function loadMemories(files) {
  let indexText = null;
  try {
    indexText = await files.read("MEMORY.md");
  } catch {
    // No index: the memory files still count.
  }
  const index = indexText === null ? [] : parseIndex(indexText);

  let listed = [];
  try {
    listed = (await files.list("memory")).filter((e) => !e.dir && /\.md$/i.test(e.name)).map((e) => `memory/${e.name}`);
  } catch {
    // No memory folder.
  }

  const byPath = new Map(index.filter((e) => MEMORY_PATH.test(e.path)).map((e) => [e.path, e]));
  const paths = [...new Set([...byPath.keys(), ...listed])].slice(0, LIMITS.files);
  const present = new Set(listed);

  const memories = [];
  const missing = [];
  const unreadable = [];
  await Promise.all(
    paths.map(async (path) => {
      const entry = byPath.get(path);
      if (!present.has(path) && listed.length > 0) {
        // The folder was listed and the file is not in it.
        missing.push(entry ?? { title: basename(path), path, hook: "" });
        return;
      }
      let text;
      try {
        text = await files.read(path);
      } catch (err) {
        if (present.has(path)) unreadable.push({ path, reason: err instanceof Error ? err.message : String(err) });
        else missing.push(entry ?? { title: basename(path), path, hook: "" });
        return;
      }
      const memory = parseMemory(path, text);
      memories.push({
        ...memory,
        name: memory.named ? memory.name : entry?.title || memory.name,
        description: memory.description || entry?.hook || "",
        title: entry?.title ?? "",
        hook: entry?.hook ?? "",
        indexed: !!entry,
      });
    }),
  );
  // Index order first, then the files the index does not list, by name.
  const order = new Map(index.map((e, i) => [e.path, i]));
  memories.sort((a, b) => (order.get(a.path) ?? Infinity) - (order.get(b.path) ?? Infinity) || a.path.localeCompare(b.path));
  missing.sort((a, b) => a.path.localeCompare(b.path));
  unreadable.sort((a, b) => a.path.localeCompare(b.path));
  return { hasIndex: indexText !== null, index, memories, missing, unreadable };
}

// ---- Ranking -------------------------------------------------------------

/** Weight of each field in the score: a word of the name counts three times. */
const WEIGHTS = { name: 3, description: 2, body: 1 };
const K1 = 1.2;
/** Shortest query term that matches as a prefix. */
const PREFIX = 4;
const B = 0.75;

function fields(memory) {
  const name = [memory.name, memory.title && memory.title !== memory.name ? memory.title : ""].join(" ");
  const description = [memory.description, memory.hook && memory.hook !== memory.description ? memory.hook : ""].join(" ");
  return { name, description, body: memory.body ?? "" };
}

/**
 * Ranks memories for a query with BM25 over weighted fields (BM25F): the
 * frequency and the length of a memory add the name, the description and
 * the body, each with its weight. A query term of four letters or more
 * also matches the words it starts. Only memories that share a term with the
 * query come back, best first; ties keep the order given.
 * @template {{ name: string, description?: string, body?: string, title?: string, hook?: string }} M
 * @param {M[]} memories
 * @param {string} query
 * @returns {{ memory: M, score: number }[]}
 */
export function rank(memories, query) {
  const terms = [...new Set(tokenize(query))];
  if (terms.length === 0 || memories.length === 0) return [];

  const docs = memories.map((memory) => {
    const tf = new Map();
    let length = 0;
    for (const [field, text] of Object.entries(fields(memory))) {
      const weight = WEIGHTS[/** @type {keyof typeof WEIGHTS} */ (field)];
      for (const term of tokenize(text)) {
        tf.set(term, (tf.get(term) ?? 0) + weight);
        length += weight;
      }
    }
    return { memory, tf, length };
  });

  // A query term of four letters or more also matches the longer words it
  // starts: "postgres" finds "postgresql", "prefer" finds "preference".
  const frequency = (d, t) => {
    let f = d.tf.get(t) ?? 0;
    if (t.length >= PREFIX) for (const [term, count] of d.tf) if (term !== t && term.startsWith(t)) f += count;
    return f;
  };

  const n = docs.length;
  const average = docs.reduce((sum, d) => sum + d.length, 0) / n || 1;
  const idf = new Map(
    terms.map((t) => {
      const df = docs.filter((d) => frequency(d, t) > 0).length;
      return [t, Math.log(1 + (n - df + 0.5) / (df + 0.5))];
    }),
  );

  const scored = [];
  docs.forEach((d, i) => {
    let score = 0;
    for (const t of terms) {
      const f = frequency(d, t);
      if (!f) continue;
      score += /** @type {number} */ (idf.get(t)) * ((f * (K1 + 1)) / (f + K1 * (1 - B + (B * d.length) / average)));
    }
    if (score > 0) scored.push({ memory: d.memory, score, i });
  });
  scored.sort((a, b) => b.score - a.score || a.i - b.i);
  return scored.map(({ memory, score }) => ({ memory, score }));
}

// ---- Recall --------------------------------------------------------------

function line(memory) {
  const type = memory.type ? ` [${memory.type}]` : "";
  return `- ${memory.path}${type} — ${memory.name}${memory.description ? `: ${memory.description}` : ""}`;
}

/** Clamps the limit of the tool: an integer from 1 to 10, 3 by default. */
export function clampLimit(limit) {
  const n = typeof limit === "number" && Number.isFinite(limit) ? Math.trunc(limit) : 3;
  return Math.min(10, Math.max(1, n));
}

/**
 * The result of memory_recall: the full text of the best memories, with
 * their path, then the others in one line each. Bounded in size.
 * @param {Awaited<ReturnType<typeof loadMemories>>} store
 * @param {string} query
 * @param {number} [limit]
 * @returns {{ content: string, status: "ok" | "error" }}
 */
export function recall(store, query, limit) {
  const max = clampLimit(limit);
  const { memories, missing, unreadable } = store;
  const notes = [];
  if (missing.length) notes.push(`Index entries without a file (fix or remove these lines of MEMORY.md): ${missing.map((m) => m.path).join(", ")}.`);
  if (unreadable.length) notes.push(`Unreadable memory files: ${unreadable.map((m) => `${m.path} (${m.reason})`).join(", ")}.`);

  if (memories.length === 0) {
    const what = store.hasIndex ? "MEMORY.md lists no readable memory." : "There is no memory yet: MEMORY.md and memory/ do not exist.";
    return { content: [what, ...notes].join("\n"), status: "ok" };
  }

  const q = typeof query === "string" ? query.trim() : "";
  if (tokenize(q).length === 0) {
    const content = [
      q ? `The query "${q}" has no searchable word: give words that describe what you look for.` : "The query is empty: give words that describe what you look for.",
      "",
      `Memories (${memories.length}):`,
      ...memories.map(line),
      ...(notes.length ? ["", ...notes] : []),
    ].join("\n");
    return { content: bound(content), status: "error" };
  }

  const ranked = rank(memories, q);
  const best = ranked.slice(0, max).map((r) => r.memory);
  const others = memories.filter((m) => !best.includes(m));
  const parts = [];
  if (best.length === 0) {
    parts.push(`No memory matches "${q}".`);
  } else {
    parts.push(`Memories that match "${q}", best first (${best.length} of ${memories.length}):`);
    let room = LIMITS.total - 2000;
    for (const m of best) {
      const header = [`## ${m.path}`, `name: ${m.name}`];
      if (m.type) header.push(`type: ${m.type}`);
      if (m.description) header.push(`description: ${m.description}`);
      let body = m.body;
      const cap = Math.max(500, Math.min(LIMITS.body, room));
      if (body.length > cap) body = `${body.slice(0, cap)}\n[Truncated: ${body.length - cap} more characters. Read ${m.path} with read_file for the rest.]`;
      room -= body.length;
      parts.push("", ...header, "", body || "(empty)");
    }
  }
  if (others.length) parts.push("", best.length ? "Other memories:" : `Memories (${others.length}):`, ...others.map(line));
  if (notes.length) parts.push("", ...notes);
  return { content: bound(parts.join("\n")), status: "ok" };
}

function bound(text) {
  if (text.length <= LIMITS.total) return text;
  return `${text.slice(0, LIMITS.total)}\n[Result truncated at ${LIMITS.total} characters.]`;
}
