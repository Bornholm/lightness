// Diagram: a graph or a bar chart drawn by hand in SVG, with a text version
// for screen readers and for whoever prefers it. Non-blocking: the turn goes
// on while it is shown.
import { connect } from "./lightness-sdk.js";
import { fatal, h, mount } from "./dom.js";

const root = /** @type {HTMLElement} */ (document.getElementById("root"));
const SVG = "http://www.w3.org/2000/svg";
const number = new Intl.NumberFormat("fr-FR", { maximumFractionDigits: 2 });

/** @returns {SVGElement} */
function s(tag, attrs = {}, ...children) {
  const el = document.createElementNS(SVG, tag);
  for (const [key, value] of Object.entries(attrs)) if (value !== undefined) el.setAttribute(key, String(value));
  for (const child of children) if (child) el.append(child instanceof Node ? child : document.createTextNode(String(child)));
  return el;
}

const short = (text, max) => (text.length > max ? text.slice(0, max - 1) + "…" : text);

// ---- Graph ---------------------------------------------------------------

function graph(nodes, edges) {
  const W = 150, H = 40, GX = 70, GY = 24, PAD = 12;
  const known = new Map(nodes.map((n) => [n.id, n]));
  const links = edges.filter((e) => known.has(e.from) && known.has(e.to) && e.from !== e.to);

  // Rank of a node: the longest chain of links that leads to it, bounded
  // so that a cycle ends.
  const rank = new Map(nodes.map((n) => [n.id, 0]));
  for (let pass = 0; pass < nodes.length; pass++) {
    let moved = false;
    for (const e of links) {
      const next = rank.get(e.from) + 1;
      if (next > rank.get(e.to) && next < nodes.length) {
        rank.set(e.to, next);
        moved = true;
      }
    }
    if (!moved) break;
  }

  const columns = [];
  for (const n of nodes) (columns[rank.get(n.id)] ??= []).push(n.id);
  const dense = columns.filter(Boolean);
  const place = new Map();
  dense.forEach((column, x) => column.forEach((id, y) => place.set(id, { x: PAD + x * (W + GX), y: PAD + y * (H + GY) })));

  const width = PAD * 2 + dense.length * W + (dense.length - 1) * GX;
  const height = PAD * 2 + Math.max(...dense.map((c) => c.length)) * (H + GY) - GY;

  const svg = s("svg", { viewBox: `0 0 ${width} ${height}`, width, height, "aria-hidden": "true", focusable: "false" });
  svg.append(
    s("defs", {}, s("marker", { id: "arrow", viewBox: "0 0 10 10", refX: 10, refY: 5, markerWidth: 8, markerHeight: 8, orient: "auto-start-reverse" }, s("path", { class: "arrow-head", d: "M0,0 L10,5 L0,10 z", fill: "#57606c" }))),
  );

  for (const e of links) {
    const a = place.get(e.from), b = place.get(e.to);
    let d, lx, ly;
    if (b.x > a.x) {
      const x1 = a.x + W, y1 = a.y + H / 2, x2 = b.x, y2 = b.y + H / 2, mid = (x1 + x2) / 2;
      d = `M${x1},${y1} C${mid},${y1} ${mid},${y2} ${x2},${y2}`;
      lx = mid; ly = (y1 + y2) / 2 - 4;
    } else {
      // A link back or within a column goes around, below the boxes.
      const x1 = a.x + W / 2, y1 = a.y + H, x2 = b.x + W / 2, y2 = b.y + H, low = Math.max(y1, y2) + GY / 2 + 6;
      d = `M${x1},${y1} C${x1},${low} ${x2},${low} ${x2},${y2}`;
      lx = (x1 + x2) / 2; ly = low;
    }
    svg.append(s("path", { d, class: "edge", "marker-end": "url(#arrow)" }));
    if (e.label) svg.append(s("text", { x: lx, y: ly, class: "edge-label", "text-anchor": "middle" }, short(e.label, 18)));
  }

  for (const n of nodes) {
    const p = place.get(n.id);
    svg.append(
      s("g", { class: "node" }, s("rect", { x: p.x, y: p.y, width: W, height: H, rx: 8 }), s("text", { x: p.x + W / 2, y: p.y + H / 2 + 4, "text-anchor": "middle" }, short(n.label, 20))),
    );
  }

  const label = (id) => known.get(id)?.label ?? id;
  const text = [
    h("h2", null, `Nœuds (${nodes.length})`),
    h("ul", null, nodes.map((n) => h("li", null, n.label))),
    h("h2", null, `Liens (${links.length})`),
    links.length
      ? h("ul", null, links.map((e) => h("li", null, `${label(e.from)} vers ${label(e.to)}${e.label ? ` : ${e.label}` : ""}`)))
      : h("p", null, "Aucun lien."),
  ];
  return { svg, text };
}

// ---- Bars ----------------------------------------------------------------

function bars(series, unit) {
  const LABEL = 150, AREA = 360, VALUE = 90, ROW = 30, PAD = 8;
  const values = series.map((p) => p.value);
  const max = Math.max(0, ...values), min = Math.min(0, ...values);
  const span = max - min || 1;
  const zero = LABEL + ((0 - min) / span) * AREA;
  const width = LABEL + AREA + VALUE, height = PAD * 2 + series.length * ROW;
  const suffix = unit ? ` ${unit}` : "";

  const svg = s("svg", { viewBox: `0 0 ${width} ${height}`, width, height, "aria-hidden": "true", focusable: "false" });
  series.forEach((p, i) => {
    const y = PAD + i * ROW;
    const x = p.value >= 0 ? zero : zero - (Math.abs(p.value) / span) * AREA;
    const w = Math.max(1, (Math.abs(p.value) / span) * AREA);
    svg.append(
      s("text", { x: LABEL - 8, y: y + ROW / 2 + 4, "text-anchor": "end", class: "bar-label" }, short(p.label, 22)),
      s("rect", { x, y: y + 5, width: w, height: ROW - 10, rx: 3, class: p.value < 0 ? "bar negative" : "bar" }),
      s("text", { x: LABEL + AREA + 6, y: y + ROW / 2 + 4, class: "bar-value" }, number.format(p.value) + suffix),
    );
  });
  svg.append(s("line", { x1: zero, x2: zero, y1: PAD / 2, y2: height - PAD / 2, class: "axis" }));

  const text = h(
    "table",
    null,
    h("thead", null, h("tr", null, h("th", { scope: "col" }, "Libellé"), h("th", { scope: "col" }, unit ? `Valeur (${unit})` : "Valeur"))),
    h("tbody", null, series.map((p) => h("tr", null, h("th", { scope: "row" }, p.label), h("td", { class: "num" }, number.format(p.value))))),
  );
  return { svg, text };
}

// ---- View ----------------------------------------------------------------

let showText = false;

function render(lightness, interaction) {
  const request = interaction.request;
  const drawn = request.kind === "bars" ? bars(request.series ?? [], request.unit) : graph(request.nodes ?? [], request.edges ?? []);

  const alternative = h("div", { id: "text-version", class: showText ? "text-version" : "text-version sr-only" }, h("p", { class: "sr-only" }, `Version texte du diagramme « ${request.title} ».`), drawn.text);
  const toggle = h(
    "button",
    {
      type: "button",
      class: "quiet",
      "aria-expanded": showText ? "true" : "false",
      "aria-controls": "text-version",
      onclick: () => {
        showText = !showText;
        render(lightness, interaction);
        root.querySelector("button")?.focus();
      },
    },
    showText ? "Masquer la version texte" : "Afficher la version texte",
  );

  mount(root, h("figure", null, h("figcaption", null, request.title), h("div", { class: "canvas" }, drawn.svg), toggle, alternative));
}

connect()
  .then((lightness) => {
    lightness.onInteraction("show", (interaction) => render(lightness, interaction));
  })
  .catch(fatal);
