// Tests of the ranking and the file parsing of the memory extension.
// Run with: node --test extensions/tests/
import { test } from "node:test";
import assert from "node:assert/strict";
import { clampLimit, fold, LIMITS, loadMemories, parseIndex, parseMemory, rank, recall, tokenize } from "../memory/rank.js";

/** A fake file API over a map of paths, like the one of the SDK. */
function workspace(files) {
  return {
    async read(path) {
      if (!(path in files)) throw Object.assign(new Error(`${path} n'existe pas.`), { code: "not_found" });
      return files[path];
    },
    async list(dir) {
      const prefix = dir ? `${dir}/` : "";
      const names = Object.keys(files).filter((p) => p.startsWith(prefix)).map((p) => p.slice(prefix.length));
      if (dir && names.length === 0) throw Object.assign(new Error(`${dir} n'existe pas.`), { code: "not_found" });
      return [...new Set(names.map((n) => n.split("/")[0]))].map((name) => ({ name, dir: names.some((n) => n.startsWith(`${name}/`)), size: 0 }));
    },
  };
}

const memo = (name, description, type, body) => `---\nname: ${name}\ndescription: ${description}\ntype: ${type}\n---\n\n${body}\n`;

const FILES = {
  "MEMORY.md": [
    "# Mémoire",
    "",
    "- [Style des commits](memory/commits.md) — Conventional Commits, une seule ligne",
    "- [Base de données](memory/database.md) — PostgreSQL 16 en production",
    "- [Tableau de bord](memory/dashboard.md) — où trouver les métriques",
    "- [Préférences de rédaction](memory/redaction.md) — français, accents, pas d'emoji",
  ].join("\n"),
  "memory/commits.md": memo("Style des commits", "Messages de commit au format Conventional Commits", "feedback", "Une seule ligne, sans corps. Type et portée : fix(api): …"),
  "memory/database.md": memo("Base de données", "Le serveur de production utilise PostgreSQL 16", "project", "Les migrations passent par goose. Ne jamais lancer de migration le vendredi."),
  "memory/dashboard.md": memo("Tableau de bord", "Grafana de l'équipe", "reference", "Les métriques de latence sont sur le tableau « API » de Grafana."),
  "memory/redaction.md": memo("Préférences de rédaction", "L'utilisateur écrit en français et veut tous les accents", "user", "Pas d'emoji. Phrases courtes."),
};

test("fold and tokenize: case, accents, elisions, stop words, plurals", () => {
  assert.equal(fold("Préférée À ÉTÉ"), "preferee a ete");
  assert.deepEqual(tokenize("L'agent préfère les Tables"), ["agent", "prefer", "tabl"]);
  assert.deepEqual(tokenize("the user's tables"), ["user", "tabl"]);
  assert.deepEqual(tokenize("table"), tokenize("tables"));
  assert.deepEqual(tokenize("classes"), tokenize("class"));
  assert.deepEqual(tokenize("  ,;: "), []);
  assert.deepEqual(tokenize("le la les of the"), []);
  assert.deepEqual(tokenize("PostgreSQL 16"), ["postgresql", "16"]);
});

test("parseMemory reads the header and the body", () => {
  const m = parseMemory("memory/a.md", '---\r\nname: "Nom"\r\ndescription: Une description\r\ntype: Feedback\r\nautre: x\r\n---\r\nLe texte.\r\n');
  assert.equal(m.name, "Nom");
  assert.equal(m.description, "Une description");
  assert.equal(m.type, "feedback");
  assert.equal(m.body, "Le texte.");
  assert.ok(m.hasHeader);
});

test("parseMemory without header falls back on the heading, then the file name", () => {
  const withHeading = parseMemory("memory/notes.md", "# Mes notes\n\nDu texte.");
  assert.equal(withHeading.hasHeader, false);
  assert.equal(withHeading.name, "Mes notes");
  assert.equal(withHeading.description, "");
  assert.equal(withHeading.type, null);
  assert.equal(withHeading.body, "# Mes notes\n\nDu texte.");
  assert.equal(parseMemory("memory/vrac.md", "Juste du texte.").name, "vrac");
  assert.equal(parseMemory("memory/t.md", "---\ntype: inconnu\n---\nx").type, null);
});

test("parseIndex reads the lines of the index and ignores the rest", () => {
  const entries = parseIndex("# Titre\n\n- [A](memory/a.md) — accroche a\n* [B](./memory/b.md) - accroche b\n- [C](memory/c.md)\nTexte libre\n- pas un lien");
  assert.deepEqual(entries, [
    { title: "A", path: "memory/a.md", hook: "accroche a" },
    { title: "B", path: "memory/b.md", hook: "accroche b" },
    { title: "C", path: "memory/c.md", hook: "" },
  ]);
});

test("rank puts the relevant memory first", async () => {
  const store = await loadMemories(workspace(FILES));
  assert.equal(store.memories.length, 4);
  const top = (q) => rank(store.memories, q)[0]?.memory.path;
  assert.equal(top("format des messages de commit"), "memory/commits.md");
  assert.equal(top("which database in production?"), "memory/database.md");
  assert.equal(top("migration postgres"), "memory/database.md");
  assert.equal(top("où sont les métriques de latence"), "memory/dashboard.md");
  assert.equal(top("emoji"), "memory/redaction.md");
  assert.equal(top("postgres"), "memory/database.md");
  assert.equal(top("ce que l'utilisateur a préféré"), "memory/redaction.md");
});

test("rank: a short term does not match as a prefix", () => {
  const memories = [{ name: "Apéro", description: "", body: "" }, { name: "API", description: "", body: "" }];
  assert.deepEqual(rank(memories, "ap").map((r) => r.memory.name), []);
  assert.deepEqual(rank(memories, "api").map((r) => r.memory.name), ["API"]);
});

test("rank ignores accents and case, in the query and in the memories", async () => {
  const store = await loadMemories(workspace(FILES));
  assert.equal(rank(store.memories, "PREFERENCES REDACTION")[0].memory.path, "memory/redaction.md");
  assert.equal(rank(store.memories, "base de donnees")[0].memory.path, "memory/database.md");
  assert.equal(rank(store.memories, "métriques")[0].memory.path, rank(store.memories, "metriques")[0].memory.path);
});

test("rank weighs the name above the body", () => {
  const memories = [
    { name: "Divers", description: "", body: "On parle aussi de déploiement ici, en passant." },
    { name: "Déploiement", description: "Comment déployer", body: "Avec make deploy." },
  ];
  assert.equal(rank(memories, "déploiement")[0].memory.name, "Déploiement");
});

test("rank returns nothing for an empty query or no match", async () => {
  const store = await loadMemories(workspace(FILES));
  assert.deepEqual(rank(store.memories, ""), []);
  assert.deepEqual(rank(store.memories, "les de la"), []);
  assert.deepEqual(rank(store.memories, "kubernetes"), []);
  assert.deepEqual(rank([], "commit"), []);
});

test("loadMemories: no memory at all", async () => {
  const store = await loadMemories(workspace({ "README.md": "x" }));
  assert.equal(store.hasIndex, false);
  assert.deepEqual(store.memories, []);
  const result = recall(store, "commit");
  assert.equal(result.status, "ok");
  assert.match(result.content, /no memory yet/i);
});

test("loadMemories: an index line without its file", async () => {
  const store = await loadMemories(workspace({ "MEMORY.md": "- [Perdu](memory/perdu.md) — n'existe plus\n- [Là](memory/la.md) — existe", "memory/la.md": memo("Là", "présent", "project", "Texte.") }));
  assert.deepEqual(store.memories.map((m) => m.path), ["memory/la.md"]);
  assert.deepEqual(store.missing.map((m) => m.path), ["memory/perdu.md"]);
  assert.match(recall(store, "présent").content, /without a file.*memory\/perdu\.md/);
});

test("loadMemories: an index without memory folder, and files without index", async () => {
  const onlyIndex = await loadMemories(workspace({ "MEMORY.md": "- [A](memory/a.md) — a" }));
  assert.equal(onlyIndex.hasIndex, true);
  assert.deepEqual(onlyIndex.missing.map((m) => m.path), ["memory/a.md"]);
  assert.match(recall(onlyIndex, "a").content, /lists no readable memory/);

  const noIndex = await loadMemories(workspace({ "memory/libre.md": "Une note sans en-tête sur Grafana." }));
  assert.equal(noIndex.hasIndex, false);
  assert.equal(noIndex.memories[0].name, "libre");
  assert.equal(noIndex.memories[0].indexed, false);
  assert.match(recall(noIndex, "grafana").content, /## memory\/libre\.md/);
});

test("loadMemories takes the description from the index when the header has none", async () => {
  const store = await loadMemories(workspace({ "MEMORY.md": "- [Titre](memory/x.md) — l'accroche", "memory/x.md": "Corps seul." }));
  assert.equal(store.memories[0].name, "Titre");
  assert.equal(store.memories[0].description, "l'accroche");
});

test("recall gives the full text of the best ones, then one line for the others", async () => {
  const store = await loadMemories(workspace(FILES));
  const { content, status } = recall(store, "commit", 1);
  assert.equal(status, "ok");
  assert.match(content, /^Memories that match "commit", best first \(1 of 4\):/);
  assert.match(content, /## memory\/commits\.md\nname: Style des commits\ntype: feedback\ndescription: Messages de commit/);
  assert.match(content, /Une seule ligne, sans corps\./);
  assert.match(content, /Other memories:\n- memory\/database\.md \[project\] — Base de données: Le serveur/);
  assert.doesNotMatch(content, /goose/);
});

test("recall with an empty query is an error that lists the memories", async () => {
  const store = await loadMemories(workspace(FILES));
  for (const q of ["", "   ", "le la", undefined]) {
    const result = recall(store, /** @type {any} */ (q));
    assert.equal(result.status, "error");
    assert.match(result.content, /memory\/commits\.md/);
  }
});

test("recall without match lists the memories", async () => {
  const store = await loadMemories(workspace(FILES));
  const { content, status } = recall(store, "kubernetes");
  assert.equal(status, "ok");
  assert.match(content, /^No memory matches "kubernetes"\./);
  assert.match(content, /Memories \(4\):/);
});

test("recall: limits", async () => {
  assert.equal(clampLimit(undefined), 3);
  assert.equal(clampLimit(0), 1);
  assert.equal(clampLimit(99), 10);
  assert.equal(clampLimit(2.7), 2);
  assert.equal(clampLimit("5"), 3);

  const files = { "MEMORY.md": "" };
  for (let i = 0; i < 15; i++) files[`memory/m${i}.md`] = memo(`Mémoire ${i}`, "sur le café", "project", `Café numéro ${i}.`);
  const store = await loadMemories(workspace(files));
  const ten = recall(store, "café", 50).content;
  assert.equal((ten.match(/^## /gm) ?? []).length, 10);
  assert.equal((recall(store, "café").content.match(/^## /gm) ?? []).length, 3);

  const long = await loadMemories(workspace({ "memory/long.md": memo("Long", "un long texte", "project", "mot ".repeat(5000)) }));
  const truncated = recall(long, "long").content;
  assert.match(truncated, /\[Truncated: \d+ more characters\. Read memory\/long\.md with read_file for the rest\.\]/);
  assert.ok(truncated.length < LIMITS.body + 1000);

  const many = {};
  for (let i = 0; i < 10; i++) many[`memory/g${i}.md`] = memo(`Gros ${i}`, "gros", "project", "gros ".repeat(3000));
  const big = recall(await loadMemories(workspace(many)), "gros", 10).content;
  assert.ok(big.length <= LIMITS.total + 100, `result of ${big.length} characters`);
});

test("/remember asks the agent to save the fact, or says what to type", async () => {
  const { remember } = await import("../memory/remember.js");
  assert.match(remember("  les montants sont HT ").prompt, /^Remember this, as a memory of this workspace, following your rules on memory: les montants sont HT$/);
  assert.match(remember("").notice, /Écrivez ce que l'agent doit retenir/);
  assert.equal(remember(undefined).prompt, undefined);
  assert.match(remember("x").notice, /il enregistre ce souvenir/);
});
