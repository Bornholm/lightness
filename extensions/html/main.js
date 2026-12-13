// HTML preview: shows a page of the workspace as a browser renders it. The
// server serves the last published revision at a preview address, so the
// relative links of the page (styles, images, scripts, other pages) work.
// The page runs in a frame without origin: its scripts run, but they cannot
// read this frame, the application or any cookie, nor call the network.
import { connect } from "./lightness-sdk.js";
import { fatal, h, mount } from "./dom.js";

const root = /** @type {HTMLElement} */ (document.getElementById("root"));

/** Adds a query parameter before the fragment of a URL, to defeat the cache. */
function withParam(url, name, value) {
  const hash = url.indexOf("#");
  const head = hash < 0 ? url : url.slice(0, hash);
  const tail = hash < 0 ? "" : url.slice(hash);
  return `${head}${head.includes("?") ? "&" : "?"}${name}=${encodeURIComponent(value)}${tail}`;
}

function errorText(err) {
  const code = /** @type {any} */ (err)?.code;
  const message = err instanceof Error ? err.message : String(err);
  if (code === "capability_denied") return `L'aperçu est refusé : l'administrateur n'a pas accordé la capacité « preview » à cette extension. (${message})`;
  if (code === "not_found") return `Ce fichier n'a pas encore été publié, ou n'existe plus : l'aperçu montre la dernière révision publiée. (${message})`;
  return `L'aperçu n'a pas pu être ouvert : ${message}`;
}

/** @param {import("./lightness-sdk.js").Lightness} lightness */
function start(lightness) {
  let path = "";
  /** The preview address last given by the server, without our parameter. */
  let base = "";
  let reloads = 0;
  let generation = 0;
  /** @type {"desktop" | "mobile"} */
  let width = "desktop";

  const pathLabel = h("p", { class: "path" });
  const status = h("p", { class: "sr-only", role: "status" });
  const reload = h("button", { type: "button", class: "quiet", onclick: () => void show() }, "Recharger");
  const desktop = h("button", { type: "button", class: "quiet", "aria-pressed": "true", onclick: () => setWidth("desktop") }, "Bureau");
  const mobile = h("button", { type: "button", class: "quiet", "aria-pressed": "false", onclick: () => setWidth("mobile") }, "Mobile");
  // Never allow-same-origin, allow-popups or allow-top-navigation: the page
  // stays without origin and cannot open or replace anything.
  const frame = /** @type {HTMLIFrameElement} */ (h("iframe", { sandbox: "allow-scripts", referrerpolicy: "no-referrer" }));
  const stage = h("div", { class: "stage desktop" });

  frame.addEventListener("load", () => {
    stage.removeAttribute("aria-busy");
    if (base) status.textContent = "Aperçu chargé.";
  });

  const heading = h("h1", { class: "sr-only" }, "Aperçu HTML");
  mount(
    root,
    heading,
    h(
      "div",
      { class: "toolbar", role: "group", "aria-label": "Commandes de l'aperçu" },
      reload,
      h("div", { class: "segmented", role: "group", "aria-label": "Largeur de l'aperçu" }, desktop, mobile),
      pathLabel,
    ),
    stage,
    status,
  );

  function setWidth(next) {
    width = next;
    desktop.setAttribute("aria-pressed", String(width === "desktop"));
    mobile.setAttribute("aria-pressed", String(width === "mobile"));
    stage.className = `stage ${width}`;
  }

  function showError(err) {
    base = "";
    frame.removeAttribute("src");
    stage.removeAttribute("aria-busy");
    mount(stage, h("p", { class: "error", role: "alert" }, errorText(err)));
  }

  /** Asks for the preview address again and loads the page. */
  async function show() {
    if (!path) return;
    const mine = ++generation;
    stage.setAttribute("aria-busy", "true");
    status.textContent = "Chargement de l'aperçu…";
    let url;
    try {
      url = await lightness.files.preview(path);
    } catch (err) {
      if (mine === generation) showError(err);
      return;
    }
    if (mine !== generation) return;
    if (typeof url !== "string" || !url) {
      showError(new Error("le serveur n'a pas donné d'adresse."));
      return;
    }
    let src = url;
    if (url === base) {
      // Same token: the same address would come from the cache.
      reloads += 1;
      src = withParam(url, "lightness-reload", String(reloads));
    } else {
      base = url;
      reloads = 0;
    }
    if (frame.parentNode !== stage) mount(stage, frame);
    frame.src = src;
  }

  lightness.viewer("page", (file) => {
    if (file.path !== path) {
      path = file.path;
      base = "";
      pathLabel.textContent = path;
      pathLabel.setAttribute("title", path);
      frame.setAttribute("title", `Aperçu de ${path}`);
      heading.textContent = `Aperçu de ${path}`;
    }
    return show();
  });
}

connect().then(start).catch(fatal);
