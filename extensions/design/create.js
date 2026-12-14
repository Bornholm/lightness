// design_create: starts a design system of the workspace, in the format of
// the design systems of OpenDesign, from the sources the user gives (a brand
// charter, a PDF, a description). It writes a reference design system and
// the craft rules under .design/, and the brief that says how to write the
// new one under design-systems/<id>/. Once written, the catalogue holds it
// like the design systems of the collections.
import { WORKSPACE } from "./catalog.js";
import { BRIEF_FILE, DIR, LIMITS, checkOwned, digest, readSettings, writeOut } from "./compose.js";
import { join } from "./plugin.js";
import { WORKSPACE_DIR } from "./tools.js";

/** The form of the id of a design system: the name of its directory. */
export const ID = /^[a-z0-9][a-z0-9-]{0,62}$/;

/** The files of a reference design system worth reading, in this order. */
const REFERENCE_FILES = ["DESIGN.md", "tokens.css", "components.html", "USAGE.md", "manifest.json"];
/** The craft rules a design system is checked against, when the collections have them. */
const CRAFT = ["color", "typography", "accessibility-baseline", "spacing", "layout"];

/**
 * Picks the reference: the one asked for, else the design system of the
 * workspace, else the first of the collections that has tokens and
 * components. Null when the collections hold none.
 */
function reference(catalog, asked, chosen, id) {
  if (asked) return catalog.designSystem(asked);
  if (chosen && chosen !== id) {
    try {
      return catalog.designSystem(chosen);
    } catch {
      // Gone: take another.
    }
  }
  const systems = catalog.search({ kind: "design-system" }).filter((entry) => entry.source !== WORKSPACE);
  return systems.find((entry) => entry.look?.tokens && entry.look?.components) ?? systems[0] ?? null;
}

/** Writes the brief and the files it points to. Returns the text for the agent. */
export async function create(state, workspace, args = {}) {
  const { catalog, sources } = state;
  const id = String(args.id ?? "").trim();
  if (!ID.test(id)) throw new Error('id must be the name of the design system as a key: lower case letters, digits and "-", such as "cadoles"');
  const name = String(args.name ?? "").trim() || id;
  const warnings = [];

  const ref = reference(catalog, String(args.reference ?? "").trim(), (await readSettings(workspace)).design_system, id);
  const previous = await checkOwned(workspace, args.force === true);

  // What to copy, read before anything is written.
  const writes = [];
  const manifest = { plugin: "design_create", design_system: id, reference: ref ? `${ref.source}/${ref.id}` : "", craft: [], files: {} };
  const copy = async (source, paths) => {
    const texts = await sources.get(source).read(paths.map((path) => path.src));
    for (const { src, dst } of paths) {
      const text = texts.get(src);
      if (typeof text !== "string" || text.length > LIMITS.fileChars) continue;
      writes.push([dst, text]);
      manifest.files[dst] = digest(text);
    }
  };
  if (ref) {
    const present = new Set(sources.get(ref.source).files.map((file) => file.path));
    const paths = REFERENCE_FILES.map((file) => ({ src: join(ref.path, file), dst: `reference/${file}` })).filter((path) => present.has(path.src));
    await copy(ref.source, paths);
  } else {
    warnings.push("no design system in the collections to show the format: follow the brief alone");
  }
  for (const slug of CRAFT) {
    const found = catalog.craft(slug, ref?.source ?? "");
    if (!found) continue;
    await copy(found.source, [{ src: found.path, dst: `craft/${slug}.md` }]);
    if (`craft/${slug}.md` in manifest.files) manifest.craft.push(slug);
  }

  const exists = catalog.index(WORKSPACE)?.plugins.some((entry) => entry.id === id) ?? false;
  const brief = render({ id, name, brief: String(args.brief ?? "").trim(), ref, craft: manifest.craft, exists, references: Object.keys(manifest.files).filter((path) => path.startsWith("reference/")) });
  const files = await writeOut(workspace, previous, manifest, writes, brief, warnings);

  const notes = [`Wrote ${files.length} files under ${DIR}/. This is ${DIR}/${BRIEF_FILE}: follow it now.`];
  for (const warning of warnings) notes.push(`Warning: ${warning}.`);
  return `${notes.join("\n")}\n\n${brief}`;
}

function render({ id, name, brief, ref, craft, exists, references }) {
  const dir = `${WORKSPACE_DIR}/${id}`;
  const code = (path) => `\`${path}\``;
  const lines = [];
  const w = (line = "") => lines.push(line);

  w("# Design brief");
  w();
  w(`Task: ${exists ? "rework" : "create"} the design system ${name} (${id}), in ${code(dir + "/")}.`);
  w();
  w("## Request");
  w();
  w(brief || "The user did not say more: ask what the design system is for, and from which sources.");
  w();
  w("## Sources");
  w();
  w("- The brand comes from the sources the user gives, never from you: the files of the workspace (list_dir), what the user writes.");
  w("- Read a PDF with pdf_read: it gives the text and the colours the document uses, most used first. The colours of a brand charter are its palette; keep their exact values.");
  w("- An image or a font file cannot be read here: ask the user what it shows.");
  w("- Before writing, ask the user at once, in the conversation, what the sources leave open: the products the design system serves, light or dark themes, the fonts, the tone. Skip what the sources answer.");
  w();
  w("## Format");
  w();
  if (ref) {
    w(`It follows the format of the design systems of the collections. ${code(DIR + "/reference/")} holds one of them, ${ref.id}: read ${references.map((path) => code(`${DIR}/${path}`)).join(", ")} for the files, the sections and the level of detail expected. Take its form, not its look.`);
    w();
  }
  w(`Write these files in ${code(dir + "/")}:`);
  w();
  w(`1. ${code("DESIGN.md")}: \`# ${name}\`, then a quote block with \`> Category: <category>\` and a one-line summary, then the sections 1. Visual Theme & Atmosphere, 2. Color, 3. Typography, 4. Spacing & Grid, 5. Layout & Composition, 6. Components, 7. Motion & Interaction, 8. Voice & Brand, 9. Anti-patterns. Give each colour its hex value and its role: background, surface, text, muted text, border, primary, accent, success, warning, danger.`);
  w(`2. ${code("tokens.css")}: one \`:root\` block of custom properties: the colours (\`--color-…\`), the font families with system fallbacks, the sizes, weights and line heights of the type scale, the spacing scale, the radii, the shadows. A dark theme, if the user wants one, goes under \`[data-theme="dark"]\`.`);
  w(`3. ${code("components.html")}: one page that links ${code("tokens.css")} and shows the base layout of an application (header, navigation, content, footer) and the components: buttons (primary, secondary, quiet, danger, disabled), form fields with label, help and error, cards, a table, alerts, tags, tabs, pagination. Its styles use the variables of the tokens only.`);
  w(`4. ${code("manifest.json")}: \`{"schemaVersion": "od-design-system-project/v1", "id": "${id}", "name": "${name}", "category": "…", "description": "…", "files": {"design": "DESIGN.md", "tokens": "tokens.css", "components": "components.html"}, "usage": "USAGE.md"}\`.`);
  w(`5. ${code("USAGE.md")}: how a page of an application uses it: link tokens.css, take the patterns of components.html.`);
  w();
  w("## Steps");
  w();
  w("1. discovery: read the sources, then ask the user the open questions, all at once. Wait for the answers.");
  w("2. palette: start from the colours of the sources, as they are. Complete them with neutrals and the colours of the states. Compute the contrast of each text colour on its background: 4.5:1 at least for text, 3:1 for large text and for borders of controls (WCAG AA). Write the ratios in the Color section; darken or lighten a shade that fails, and say so.");
  w("3. generate: write DESIGN.md, then tokens.css, then components.html, manifest.json and USAGE.md.");
  w(`4. preview: tell the user to open ${code(dir + "/components.html")} from the file list: its preview reloads by itself after each change.`);
  if (craft.length) w(`5. critique: check the result against ${craft.map((slug) => code(`${DIR}/craft/${slug}.md`)).join(", ")}, score it out of 5 and fix what fails. Three passes at most.`);
  else w("5. critique: check the contrast, the consistency of the scales and that components.html uses no value outside the tokens. Three passes at most.");
  w();
  w("## Then");
  w();
  w(`The design system joins the catalogue as ${id}: the user chooses it in the Design panel, or you pass design_system "${id}" to design_use to build pages with it.`);
  w();
  w(`Never write under ${code(DIR + "/")}. The preview of the workspace has no network: no remote font, script or stylesheet. Name the brand fonts in the stacks with system fallbacks, and tell the user that a font must be installed or added to the workspace to show.`);
  w("Talk to the user in their language.");
  return lines.join("\n") + "\n";
}
