// Tests of the design extension: the YAML reader, the catalogue of a
// collection and the brief written into a workspace.
// Run with: node --test extensions/tests/
import { test } from "node:test";
import assert from "node:assert/strict";
import { parseYaml } from "../design/yaml.js";
import { isDesignSystem, parseFrontmatter } from "../design/plugin.js";
import { Catalog, scan } from "../design/catalog.js";
import { DIR, LIMITS, digest, readSettings, writeSettings } from "../design/compose.js";
import { compose, loadCatalog, search, show, withWorkspace } from "../design/tools.js";
import { create } from "../design/create.js";

/** A collections API of the SDK over maps of path to text, or to bytes. */
function collections(all) {
  const log = [];
  return {
    log,
    async list() {
      return Object.entries(all).map(([key, c]) => ({ key, name: c.name ?? key, description: "", kind: c.kind ?? "design" }));
    },
    async files(key) {
      return { files: Object.entries(all[key].files).map(([path, content]) => ({ path, size: content.length })).sort((a, b) => (a.path < b.path ? -1 : 1)), truncated: false };
    },
    async read(key, paths) {
      log.push(paths.length);
      return paths.map((path) => {
        const content = all[key].files[path];
        if (content === undefined) return { path, error: "not_found" };
        if (content instanceof Uint8Array) return { path, base64: "AA==" };
        return content === "" ? { path, empty: true } : { path, text: content };
      });
    },
  };
}

/** A workspace that refuses to replace a file nobody read, like the host. */
function workspace(files = {}) {
  const read = new Set();
  return {
    files,
    async read(path) {
      if (!(path in files)) throw Object.assign(new Error(`${path} n'existe pas.`), { code: "not_found" });
      read.add(path);
      return files[path];
    },
    async write(path, content) {
      if (path in files && !read.has(path)) throw Object.assign(new Error(`${path} a changé.`), { code: "stale" });
      files[path] = content;
      read.add(path);
    },
    async list(dir) {
      const prefix = `${dir}/`;
      const names = new Map();
      for (const path of Object.keys(files)) {
        if (!path.startsWith(prefix)) continue;
        const [name, ...rest] = path.slice(prefix.length).split("/");
        names.set(name, rest.length ? { name, dir: true, size: 0 } : { name, dir: false, size: files[path].length });
      }
      if (names.size === 0) throw Object.assign(new Error(`${dir} n'existe pas.`), { code: "not_found" });
      return [...names.values()];
    },
  };
}

const skill = (name, description, body = "Do the work.") => `---\nname: ${name}\ndescription: ${description}\n---\n\n${body}\n`;

// The layout of the OpenDesign repository, in small.
const openDesign = {
  name: "OpenDesign",
  files: {
    "README.md": "# OpenDesign",
    "craft/typography.md": "# Typography\n\nUse a scale.",
    "craft/color.md": "# Colour\n",
    "craft/README.md": "# Craft",
    "assets/frames/layout.css": ".frame{}",
    "assets/frames/phone.svg": "<svg/>",
    "skills/charts/SKILL.md": skill("charts", "Draw charts."),
    "design-systems/linear-app/DESIGN.md": "# Linear\n\n> Category: Product\n> Calm, dense, monochrome.\n\nBody.",
    "design-systems/linear-app/tokens.css": ":root { --bg: #0f0f10; --accent: #5e6ad2; }",
    "design-systems/linear-app/manifest.json": JSON.stringify({ schemaVersion: "od-design-system-project/1", id: "linear-app", name: "Linear", description: "Bundled OpenDesign package for linear" }),
    "design-systems/linear-app/preview/colors.html": "<html></html>",
    "plugins/_official/design-systems/linear-app/DESIGN.md": "# Linear",
    "plugins/_official/design-systems/linear-app/open-design.json": JSON.stringify({ name: "ds-linear", license: "MIT", tags: ["dark"], od: { mode: "design-system", context: { designSystem: { ref: "linear-app" } } } }),
    "plugins/_official/atoms/critique-theater/SKILL.md": skill("critique-theater", "Critique."),
    "plugins/_official/atoms/critique-theater/open-design.json": JSON.stringify({ od: { kind: "atom" } }),
    "plugins/_official/scenarios/dashboard/SKILL.md": "---\nname: dashboard\ndescription: \"Use when: the user wants a dashboard\"\nod:\n  craft:\n    requires: [typography]\n---\n\nBuild it.",
    "plugins/_official/scenarios/dashboard/open-design.json": JSON.stringify({
      name: "od-dashboard", title: "Dashboard", description: "A live dashboard.", license: "Apache-2.0", author: { name: "OD" }, tags: ["data"],
      od: {
        kind: "scenario", mode: "live-artifact", scenario: "analytics",
        useCase: { query: { en: "A dashboard about {{topic}} for {{audience}}", fr: "Un tableau de bord sur {{topic}}" } },
        inputs: [{ name: "topic", required: true }, { name: "audience", default: "everyone" }],
        pipeline: { stages: [{ id: "build", atoms: ["file-write", "live-artifact"] }, { id: "critique", atoms: ["critique-theater"], repeat: true, until: "score >= 4" }] },
        context: { craft: ["color", "missing-rule"], skills: [{ ref: "charts" }, { ref: "absent" }] },
      },
    }),
    "plugins/_official/scenarios/dashboard/references/layout.md": "Layout notes.",
    "plugins/_official/scenarios/dashboard/examples/one/index.html": "<html>example</html>",
    "plugins/_official/scenarios/dashboard/assets/logo.png": new Uint8Array([1, 2]),
    "plugins/_official/scenarios/dashboard/.git/config": "[core]",
    "plugins/community/poster/SKILL.md": skill("poster", "Make a poster."),
    "plugins/community/poster/open-design.json": JSON.stringify({ od: { mode: "image", pipeline: { stages: [{ atoms: ["image-generate"] }] } } }),
    "plugins/community/broken/SKILL.md": skill("broken", "Broken."),
    "plugins/community/broken/open-design.json": "{ not json",
  },
};

// A repository of eskiss plugins, found by discovery.
const house = {
  name: "Maison",
  files: {
    "rapport/SKILL.md": skill("rapport", "Rapport annuel."),
    "rapport/eskiss.yaml": "name: rapport-annuel\ntitle: Rapport annuel\nlicense: MIT\nmode: prototype\ntags: [document, print]\ninputs:\n  - name: organisation\n    required: true\nbrief: \"Rapport annuel {{organisation}}.\"\ncraft: [typography]\ndesign_system: maison\n",
    "design-systems/maison/DESIGN.md": "# Maison\n\n> Category: Brand\n> La charte de la maison.\n",
    "frames/layout.css": ".f{}",
    "skills/ignored/SKILL.md": skill("ignored", "Not a plugin."),
    "a/b/c/d/SKILL.md": skill("deep", "Too deep."),
    ".hidden/x/SKILL.md": skill("hidden", "Hidden."),
  },
};

test("the YAML reader keeps scalars as text and names the line of an error", () => {
  assert.deepEqual(parseYaml("a: 1.0\nb: [x, 'y z']\nc:\n  - k: v\n    l: true\n  - plain\nd: |\n  line 1\n  line 2\ne: >-\n  folded\n  text\nf: ~\n"), {
    a: "1.0", b: ["x", "y z"], c: [{ k: "v", l: true }, "plain"], d: "line 1\nline 2\n", e: "folded text", f: null,
  });
  assert.deepEqual(parseYaml('s: "a: b # c" # comment\nt: {x: 1, y: [2, 3]}\n'), { s: "a: b # c", t: { x: "1", y: ["2", "3"] } });
  assert.deepEqual(parseYaml("a: &x 12\nb: *x\nc: 2024-01-01\nd: yes\n"), { a: "12", b: "12", c: "2024-01-01", d: "yes" });
  assert.equal(parseYaml("# nothing\n"), null);
  for (const bad of ["a:\n\tb: 1", "a: [1, 2", 'a: "open', "a: 1\na: 2"]) assert.throws(() => parseYaml(bad), /ligne/);
});

test("a front matter that is not strict YAML is still read", () => {
  assert.deepEqual(parseFrontmatter("---\nname: x\ndescription: a\n---\nbody"), { name: "x", description: "a" });
  assert.deepEqual(parseFrontmatter("no front matter"), {});
  assert.equal(parseFrontmatter("---\nname: x\ndescription: |\n  two\n  lines\nbad: [unclosed\n---\n").description, "two\nlines");
});

test("the catalogue reads the OpenDesign layout", async () => {
  const api = collections({ opendesign: openDesign, notes: { kind: "", files: { "SKILL.md": skill("notes", "Not design.") } } });
  const state = await loadCatalog(api);
  const [index] = state.catalog.indexes;

  // A collection of another kind is not read.
  assert.equal(state.catalog.indexes.length, 1);
  assert.deepEqual(index.plugins.map((p) => p.id), ["dashboard", "linear-app", "poster"]);
  assert.deepEqual(index.craft.map((c) => [c.slug, c.title]), [["color", "Colour"], ["typography", "Typography"]]);
  assert.deepEqual(index.atoms, { "critique-theater": "plugins/_official/atoms/critique-theater" });
  assert.deepEqual(index.skills, { charts: "skills/charts" });
  assert.equal(index.frames, "assets/frames");
  assert.match(index.problems.join("\n"), /plugins\/community\/broken : open-design\.json/);

  const dashboard = state.catalog.find("dashboard");
  assert.equal(dashboard.title, "Dashboard");
  assert.equal(dashboard.description, "A live dashboard.");
  assert.equal(dashboard.author, "OD");
  assert.deepEqual(dashboard.craft, ["typography", "color", "missing-rule"]);
  assert.equal(state.catalog.find("od-dashboard"), dashboard);
  assert.equal(state.catalog.find("opendesign/dashboard"), dashboard);
  assert.throws(() => state.catalog.find("dash"), /did you mean dashboard/);

  // The package and its plugin wrapper are one design system.
  const linear = state.catalog.designSystem("linear-app");
  assert.equal(linear.path, "design-systems/linear-app");
  assert.equal(linear.title, "Linear");
  assert.equal(linear.category, "Product");
  assert.equal(linear.description, "Calm, dense, monochrome.");
  assert.equal(linear.license, "MIT");
  assert.deepEqual(linear.look, { tokens: "tokens.css", components: "", pages: [{ title: "Colors", path: "preview/colors.html" }] });
  assert.equal(state.catalog.designSystem("ds-linear"), linear);

  // A plugin that generates images is listed only on demand.
  const poster = state.catalog.find("poster");
  assert.equal(poster.supported, false);
  assert.match(poster.unsupported_reason, /generates images/);
  assert.deepEqual(state.catalog.search({}).map((p) => p.id), ["dashboard", "linear-app"]);
  assert.deepEqual(state.catalog.search({ query: "DATA" }).map((p) => p.id), ["dashboard"]);
  assert.deepEqual(state.catalog.search({ kind: "design-system" }).map((p) => p.id), ["linear-app"]);

  // The files of the plugins are read in few requests.
  assert.ok(api.log.length <= 2, `the scan made ${api.log.length} requests`);

  assert.match(search(state, { query: "dashboard" }), /- dashboard \[live-artifact\] Dashboard: A live dashboard\./);
  assert.match(search(state, { kind: "design-system" }), /- linear-app \[design system\] Linear/);
  assert.match(search(state, { query: "zzz" }), /Nothing matches/);
  assert.match(show(state, { id: "dashboard" }), /Licence: Apache-2\.0[\s\S]*- topic \(required\)[\s\S]*Steps: build → critique/);
  assert.match(search({ catalog: new Catalog([]) }, {}), /No design collection/);
});

test("the catalogue discovers eskiss plugins", async () => {
  const index = await scan(await (await import("../design/tools.js")).openSource(collections({ maison: house }), { key: "maison", name: "Maison" }));
  assert.deepEqual(index.plugins.map((p) => [p.id, p.path]), [["maison", "design-systems/maison"], ["rapport-annuel", "rapport"]]);
  assert.deepEqual(index.plugins[1].aliases, ["rapport"]);
  assert.equal(index.plugins[1].manifest, "eskiss.yaml");
  assert.equal(index.frames, "frames");
  assert.deepEqual(index.problems, []);

  const listed = { ...house.files, "eskiss-index.yaml": "plugins:\n  - a/b/c/d\n" };
  const withIndex = await scan(await (await import("../design/tools.js")).openSource(collections({ maison: { files: listed } }), { key: "maison", name: "Maison" }));
  assert.deepEqual(withIndex.plugins.map((p) => p.id), ["deep"]);

  await assert.rejects(async () => scan(await (await import("../design/tools.js")).openSource(collections({ maison: { files: { "eskiss-index.yaml": "plugins: [../x]" } } }), { key: "maison", name: "Maison" })), /sort de la collection/);
});

test("design_use writes the brief and its files into the workspace", async () => {
  const state = await loadCatalog(collections({ opendesign: openDesign, maison: house }));
  const ws = workspace({ "index.html": "<html>mine</html>" });

  const out = await compose(state, ws, { plugin: "dashboard", design_system: "linear-app", brief: "Suivi des ventes", inputs: { topic: "sales", extra: 1 } }, "fr-FR");
  const brief = ws.files[`${DIR}/BRIEF.md`];
  assert.ok(out.endsWith(brief));
  assert.match(out, /Design system: linear-app\./);
  assert.match(out, /Warning: craft rule "missing-rule" not found/);
  assert.match(out, /Warning: skill "absent"/);
  assert.match(out, /Warning: input "extra" is not one the plugin takes/);
  assert.match(out, /1 file\(s\) left out: images/);

  assert.match(brief, /^# Design brief\n\nPlugin: dashboard, Dashboard \(collection opendesign\), licence Apache-2\.0\./);
  assert.match(brief, /Suivi des ventes\n\nWhat the plugin is for: Un tableau de bord sur sales\n/);
  assert.match(brief, /Inputs:\n- topic: sales\n/);
  assert.match(brief, /Follow `\.design\/plugin\/SKILL\.md`/);
  assert.match(brief, /builds on the charts skill: `\.design\/skills\/charts\/SKILL\.md`/);
  assert.match(brief, /Design system linear-app: `\.design\/design-system\/DESIGN\.md`[\s\S]*`\.design\/design-system\/tokens\.css`/);
  assert.match(brief, /Craft rules: `\.design\/craft\/typography\.md`, `\.design\/craft\/color\.md`\./);
  assert.match(brief, /2\. critique \(repeat until `score >= 4`, three passes at most\)\n   - critique-theater: .* See `\.design\/atoms\/critique-theater\/SKILL\.md`\./);
  assert.match(brief, /a self-contained live page/);
  assert.match(brief, /has no network/);
  assert.doesNotMatch(brief, /eskiss|frames/);

  const written = Object.keys(ws.files).filter((path) => path.startsWith(DIR + "/")).sort();
  assert.deepEqual(written, [
    ".design/BRIEF.md", ".design/atoms/critique-theater/SKILL.md", ".design/atoms/critique-theater/open-design.json", ".design/craft/color.md",
    ".design/craft/typography.md", ".design/design-system/DESIGN.md", ".design/design-system/tokens.css", ".design/manifest.json",
    ".design/plugin/SKILL.md", ".design/plugin/examples/one/index.html", ".design/plugin/open-design.json", ".design/plugin/references/layout.md",
    ".design/skills/charts/SKILL.md",
  ]);
  assert.equal(ws.files["index.html"], "<html>mine</html>");
  const manifest = JSON.parse(ws.files[".design/manifest.json"]);
  assert.equal(manifest.files["BRIEF.md"], digest(brief));
  assert.equal(manifest.design_system, "linear-app");

  // Used again, the files are replaced.
  await compose(state, ws, { plugin: "dashboard", design_system: "none" }, "en");
  assert.match(ws.files[".design/BRIEF.md"], /Ask the user for:\n- topic\n/);
  assert.match(ws.files[".design/BRIEF.md"], /A dashboard about \{\{topic\}\} for everyone/);
  assert.doesNotMatch(ws.files[".design/BRIEF.md"], /Design system/);

  // A file the user changed is not replaced without force.
  ws.files[".design/craft/color.md"] = "# Mine";
  await assert.rejects(() => compose(state, ws, { plugin: "dashboard" }, "en"), /changed since they were written: craft\/color\.md.*force: true/);
  await compose(state, ws, { plugin: "dashboard", force: true }, "en");
  assert.equal(ws.files[".design/craft/color.md"], "# Colour\n");
});

test("design_use follows the plugin, then the workspace, for the design system", async () => {
  const state = await loadCatalog(collections({ opendesign: openDesign, maison: house }));
  const ws = workspace();

  // The plugin imposes its own, and works with frames.
  let out = await compose(state, ws, { plugin: "rapport-annuel" }, "fr");
  assert.match(out, /Design system: maison\./);
  assert.match(ws.files[".design/BRIEF.md"], /Device frames and layout\.css: `\.design\/frames`/);
  assert.equal(ws.files[".design/frames/layout.css"], ".f{}");
  // Its craft rule comes from another collection.
  assert.equal(ws.files[".design/craft/typography.md"], "# Typography\n\nUse a scale.");

  // The one chosen for the workspace applies when nothing else is said.
  await writeSettings(ws, { design_system: "linear-app" });
  assert.deepEqual(await readSettings(ws), { design_system: "linear-app" });
  out = await compose(state, ws, { plugin: "dashboard", inputs: { topic: "x" } }, "en");
  assert.match(out, /Design system: linear-app\./);

  // One that is gone is a warning, not a failure.
  await writeSettings(ws, { design_system: "gone" });
  out = await compose(state, ws, { plugin: "dashboard", inputs: { topic: "x" } }, "en");
  assert.match(out, /Warning: design system of the workspace: no design system "gone"/);
  await assert.rejects(() => compose(state, ws, { plugin: "dashboard", design_system: "gone" }, "en"), /no design system "gone"/);

  await assert.rejects(() => compose(state, ws, { plugin: "linear-app" }, "en"), /no plugin "linear-app"/);
  await assert.rejects(() => compose(state, ws, { plugin: "poster" }, "en"), /cannot be used here: mode image generates images/);
});

test("design_use leaves out what passes the bound of a use", async () => {
  const files = { "big/SKILL.md": skill("big", "Big.") };
  for (let i = 0; i < LIMITS.files + 20; i++) files[`big/examples/e${String(i).padStart(4, "0")}.html`] = "<p>x</p>";
  files["big/references/huge.md"] = "x".repeat(LIMITS.fileChars + 1);
  const state = await loadCatalog(collections({ maison: { files } }));
  const ws = workspace();

  const out = await compose(state, ws, { plugin: "big", brief: "x" }, "en");
  assert.match(out, /1 file\(s\) left out: images, fonts and other files that are not text, or text past/);
  assert.match(out, /21 file\(s\) left out: the plugin and its context exceed/);
  assert.ok(".design/plugin/SKILL.md" in ws.files);
  assert.equal(Object.keys(JSON.parse(ws.files[".design/manifest.json"]).files).length, LIMITS.files + 1);
});

test("a collection that cannot be read does not hide the others", async () => {
  const state = await loadCatalog(collections({ opendesign: openDesign, casse: { files: { "eskiss-index.yaml": "plugins: [../x]" } }, flou: { files: { "eskiss-index.yaml": "plugins: [a, b" } } }));
  assert.ok(state.catalog.find("dashboard"));
  const out = search(state, { query: "dashboard" });
  assert.match(out, /- dashboard /);
  assert.match(out, /3 item\(s\) of the collections could not be read.*casse: .*sort de la collection.*flou: .*ligne/s);
});

test("design_use names what an earlier use left, and writes nothing when it fails", async () => {
  const state = await loadCatalog(collections({ opendesign: openDesign, maison: house }));
  const ws = workspace();
  await compose(state, ws, { plugin: "dashboard", design_system: "linear-app", brief: "A", inputs: { topic: "x" } }, "en");
  const before = { ...ws.files };

  // A method that cannot be read fails before any file is written.
  const broken = state.sources.get("maison");
  const read = broken.read;
  broken.read = async (paths) => new Map([...(await read(paths))].map(([path, text]) => [path, path.endsWith("SKILL.md") ? null : text]));
  await assert.rejects(compose(state, ws, { plugin: "rapport-annuel", brief: "B", inputs: { organisation: "x" } }, "en"), /could not be read from its collection/);
  assert.deepEqual(ws.files, before);
  broken.read = read;

  const out = await compose(state, ws, { plugin: "rapport-annuel", brief: "B", inputs: { organisation: "x" } }, "en");
  assert.match(out, /file\(s\) of an earlier use are still under \.design\/ and are not part of this brief, do not read them: .*\.design\/skills\/charts\/SKILL\.md/);
  assert.ok(!JSON.parse(ws.files[`${DIR}/manifest.json`]).files["skills/charts/SKILL.md"]);
});

test("design_create writes a reference and a brief, and the new design system joins the catalogue", async () => {
  const ws = workspace({ "Charte.pdf": "%PDF" });
  const state = await withWorkspace(await loadCatalog(collections({ opendesign: openDesign })), ws);
  await assert.rejects(create(state, ws, { id: "Cadoles SA" }), /id must be/);

  const out = await create(state, ws, { id: "cadoles", name: "Cadoles", brief: "Le design system des applications web de Cadoles, d'après la charte." });
  assert.match(out, /^Wrote \d+ files under \.design\/\. This is \.design\/BRIEF\.md: follow it now\./);
  assert.match(out, /Task: create the design system Cadoles \(cadoles\), in `design-systems\/cadoles\/`\./);
  assert.match(out, /Read a PDF with pdf_read/);
  assert.match(out, /`\.design\/reference\/` holds one of them, linear-app/);
  assert.match(out, /check the result against `\.design\/craft\/color\.md`, `\.design\/craft\/typography\.md`/);
  assert.equal(ws.files[`${DIR}/reference/tokens.css`], ":root { --bg: #0f0f10; --accent: #5e6ad2; }");
  assert.ok(!(`${DIR}/reference/preview/colors.html` in ws.files));
  assert.equal(JSON.parse(ws.files[`${DIR}/manifest.json`]).design_system, "cadoles");

  // The agent writes it: the catalogue holds it, first, and design_use takes it.
  ws.files["design-systems/cadoles/DESIGN.md"] = "# Cadoles\n\n> Category: Brand\n> Bleu nuit et orange.\n";
  ws.files["design-systems/cadoles/tokens.css"] = ":root { --color-primary: #142e3d; --color-accent: #ff944c; }";
  ws.files["design-systems/linear-app/DESIGN.md"] = "# Linear, the user's\n";
  ws.files["design-systems/notes/SKILL.md"] = skill("notes", "Not a design system.");
  const again = await withWorkspace(await loadCatalog(collections({ opendesign: openDesign })), ws);
  assert.equal(again.catalog.indexes[0].source, "workspace");
  assert.deepEqual(again.catalog.indexes[0].plugins.map((p) => p.id).sort(), ["cadoles", "linear-app"]);
  assert.match(search(again, { kind: "design-system" }), /- cadoles \[design system\] Cadoles/);
  assert.equal(again.catalog.designSystem("linear-app").source, "workspace");
  // The one of the collection is hidden: one answer, everywhere.
  assert.equal(again.catalog.find("linear-app", isDesignSystem).source, "workspace");
  assert.equal(search(again, { query: "linear", kind: "design-system" }).match(/- linear-app /g).length, 1);
  assert.ok(state.catalog.find("linear-app", isDesignSystem), "the catalogue of the collections is left as it was");

  const used = await compose(again, ws, { plugin: "dashboard", design_system: "cadoles", brief: "Ventes", inputs: { topic: "ventes" } }, "fr");
  assert.match(used, /Design system: cadoles\./);
  assert.equal(ws.files[`${DIR}/design-system/tokens.css`], ":root { --color-primary: #142e3d; --color-accent: #ff944c; }");
  assert.match(used, /file\(s\) of an earlier use are still under \.design\/.*\.design\/reference\/DESIGN\.md/);

  // Without a workspace design system, nothing is added.
  const bare = await withWorkspace(await loadCatalog(collections({ opendesign: openDesign })), workspace());
  assert.ok(bare.catalog.indexes.every((index) => index.source !== "workspace"));
});
