// A small helper to build DOM nodes, shared by the reference extensions and
// copied into each package by build.sh. Text is always set as text: nothing
// the model wrote is parsed as HTML.

/**
 * @param {string} tag
 * @param {Record<string, any> | null} [attrs]
 * @param {...(Node | string | number | null | undefined | false | Array<any>)} children
 * @returns {HTMLElement}
 */
export function h(tag, attrs, ...children) {
  const el = document.createElement(tag);
  for (const [key, value] of Object.entries(attrs ?? {})) {
    if (value === undefined || value === null || value === false) continue;
    if (key.startsWith("on") && typeof value === "function") el.addEventListener(key.slice(2).toLowerCase(), value);
    else if (key in el && typeof value !== "string") /** @type {any} */ (el)[key] = value;
    else el.setAttribute(key, value === true ? "" : String(value));
  }
  append(el, children);
  return el;
}

/** @param {Node} el @param {any[]} children */
function append(el, children) {
  for (const child of children) {
    if (child === null || child === undefined || child === false) continue;
    if (Array.isArray(child)) append(el, child);
    else el.append(child instanceof Node ? child : document.createTextNode(String(child)));
  }
}

/** Replaces the content of a node. @param {Element} el @param {...any} children */
export function mount(el, ...children) {
  el.replaceChildren();
  append(el, children);
}

/** Shows an error of the host in the page, for a frame that could not even connect. */
export function fatal(err) {
  const root = document.getElementById("root") ?? document.body;
  mount(root, h("p", { class: "error", role: "alert" }, "Cette extension n'a pas pu démarrer : ", err instanceof Error ? err.message : String(err)));
}

/**
 * Calls handler when the user submits the form: with its submit button, or
 * Enter in a one line field. A frame sandboxed without "allow-forms" never
 * fires the submit event: the form is there for its semantics only.
 * @param {HTMLFormElement} form
 * @param {() => void} handler
 */
export function onSubmit(form, handler) {
  form.addEventListener("submit", (event) => event.preventDefault());
  form.addEventListener("click", (event) => {
    const button = /** @type {HTMLElement} */ (event.target).closest("button");
    if (button && button.getAttribute("type") === "submit" && !(/** @type {HTMLButtonElement} */ (button).disabled)) {
      event.preventDefault();
      handler();
    }
  });
  form.addEventListener("keydown", (event) => {
    const target = /** @type {HTMLElement} */ (event.target);
    if (event.key === "Enter" && !event.isComposing && target.tagName === "INPUT" && !["checkbox", "radio"].includes(/** @type {HTMLInputElement} */ (target).type)) {
      event.preventDefault();
      handler();
    }
  });
}
