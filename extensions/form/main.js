// Form: a flat JSON Schema turned into an accessible form. The server is
// the judge of the answer: what it refuses is shown next to the fields.
import { connect } from "./lightness-sdk.js";
import { fatal, h, mount, onSubmit } from "./dom.js";

const root = /** @type {HTMLElement} */ (document.getElementById("root"));

/** @type {{ message: string, fields: Record<string, string> } | null} */
let failure = null;
/** @type {Record<string, any>} */
let draft = {};

/**
 * Which fields break the schema, and why, in words. The server is the judge
 * and its message is shown; this only says where to look, since the
 * message does not always name the field.
 */
function problems(schema, value) {
  /** @type {Record<string, string>} */
  const out = {};
  for (const name of schema.required ?? []) {
    if (value[name] === undefined || value[name] === "") out[name] = "Ce champ est obligatoire.";
  }
  for (const [name, spec] of Object.entries(schema.properties ?? {})) {
    const v = value[name];
    if (v === undefined || out[name]) continue;
    if (typeof v === "number") {
      if (Number.isNaN(v)) out[name] = "Un nombre est attendu.";
      else if (spec.type === "integer" && !Number.isInteger(v)) out[name] = "Un nombre entier est attendu.";
      else if (typeof spec.minimum === "number" && v < spec.minimum) out[name] = `La valeur doit être au moins ${spec.minimum}.`;
      else if (typeof spec.maximum === "number" && v > spec.maximum) out[name] = `La valeur doit être au plus ${spec.maximum}.`;
      else if (typeof spec.exclusiveMinimum === "number" && v <= spec.exclusiveMinimum) out[name] = `La valeur doit dépasser ${spec.exclusiveMinimum}.`;
      else if (typeof spec.exclusiveMaximum === "number" && v >= spec.exclusiveMaximum) out[name] = `La valeur doit rester sous ${spec.exclusiveMaximum}.`;
    } else if (typeof v === "string") {
      if (typeof spec.minLength === "number" && [...v].length < spec.minLength) out[name] = `Au moins ${spec.minLength} caractère(s).`;
      else if (typeof spec.maxLength === "number" && [...v].length > spec.maxLength) out[name] = `Au plus ${spec.maxLength} caractères.`;
      else if (typeof spec.pattern === "string") {
        try {
          if (!new RegExp(spec.pattern, "u").test(v)) out[name] = "Le format de cette valeur n'est pas celui attendu.";
        } catch {
          // A pattern JavaScript does not read: the server decides.
        }
      }
    }
  }
  return out;
}

function inputFor(name, spec, required, value, disabled, describedBy, invalid) {
  const id = `field-${name}`;
  const common = { id, name, disabled, "aria-describedby": describedBy || undefined, "aria-invalid": invalid ? "true" : undefined, "aria-required": required ? "true" : undefined };
  if (Array.isArray(spec.enum)) {
    return h(
      "select",
      common,
      h("option", { value: "" }, required ? "Choisir…" : "(aucune valeur)"),
      spec.enum.map((option, index) => h("option", { value: String(index), selected: value !== undefined && value === option }, String(option))),
    );
  }
  switch (spec.type) {
    case "boolean":
      return h("input", { ...common, type: "checkbox", checked: value === true });
    case "number":
    case "integer":
      return h("input", { ...common, type: "number", step: spec.type === "integer" ? "1" : "any", value: value ?? "", inputmode: spec.type === "integer" ? "numeric" : "decimal" });
    default:
      return spec.maxLength && spec.maxLength > 200
        ? h("textarea", { ...common, rows: 4 }, value ?? "")
        : h("input", { ...common, type: spec.format === "email" ? "email" : "text", value: value ?? "", autocomplete: "off" });
  }
}

/** Reads the form back into an object, typed as the schema says. */
function collect(form, schema) {
  const out = {};
  for (const [name, spec] of Object.entries(schema.properties ?? {})) {
    const el = form.elements.namedItem(name);
    if (!el) continue;
    if (Array.isArray(spec.enum)) {
      if (el.value !== "") out[name] = spec.enum[Number(el.value)];
    } else if (spec.type === "boolean") {
      out[name] = el.checked;
    } else if (spec.type === "number" || spec.type === "integer") {
      if (el.value.trim() !== "") out[name] = Number(el.value);
    } else if (el.value !== "" || (schema.required ?? []).includes(name)) {
      out[name] = el.value;
    }
  }
  return out;
}

function render(lightness, interaction) {
  const { title, description, schema } = interaction.request;
  const pending = interaction.status === "pending";
  const required = new Set(schema.required ?? []);
  const values = interaction.status === "answered" ? (interaction.response ?? {}) : draft;

  const fields = Object.entries(schema.properties ?? {}).map(([name, spec]) => {
    const hintID = spec.description ? `hint-${name}` : "";
    const problem = failure?.fields[name];
    const invalid = !!problem;
    const errorID = `error-${name}`;
    const describedBy = [hintID, invalid ? errorID : ""].filter(Boolean).join(" ");
    const fieldError = problem ? h("p", { class: "field-error", id: errorID }, problem) : null;
    const label = (spec.title || name) + (required.has(name) ? " (obligatoire)" : "");
    const input = inputFor(name, spec, required.has(name), values[name], !pending, describedBy, invalid);
    if (spec.type === "boolean" && !Array.isArray(spec.enum)) {
      return h("div", { class: "field" }, h("label", { for: `field-${name}`, style: "cursor:pointer;min-height:44px" }, input, label), spec.description ? h("p", { class: "hint", id: hintID }, spec.description) : null, fieldError);
    }
    return h("div", { class: "field" }, h("label", { for: `field-${name}` }, label), spec.description ? h("p", { class: "hint", id: hintID }, spec.description) : null, input, fieldError);
  });

  const error = failure ? h("p", { class: "error", id: "form-error", tabindex: "-1" }, failure.message) : null;
  const submit = h("button", { type: "submit" }, "Envoyer");

  const send = async () => {
    const response = collect(form, schema);
    draft = response;
    submit.disabled = true;
    try {
      await lightness.answer(response);
      failure = null;
    } catch (err) {
      failure = { message: err.message, fields: problems(schema, response) };
      render(lightness, lightness.context.interaction ?? interaction);
      const first = Object.keys(failure.fields)[0];
      const target = first ? root.querySelector(`#field-${CSS.escape(first)}`) : root.querySelector("#form-error");
      /** @type {HTMLElement | null} */ (target)?.focus();
    }
  };

  const form = h(
    "form",
    { novalidate: true, "aria-labelledby": title ? "form-title" : undefined },
    title ? h("h1", { id: "form-title" }, title) : null,
    description ? h("p", { class: "hint" }, description) : null,
    fields,
    error,
    pending ? h("div", { class: "actions" }, submit) : null,
  );

  let status = null;
  if (interaction.status === "answered") status = h("p", { class: "status done" }, "Formulaire envoyé.");
  else if (interaction.status === "cancelled") status = h("p", { class: "status" }, "Formulaire fermé sans réponse.");

  // What is typed and not sent yet: a new rendering keeps it.
  const keep = () => {
    if (pending) draft = collect(form, schema);
  };
  form.addEventListener("input", keep);
  form.addEventListener("change", keep);
  onSubmit(form, send);
  mount(root, form, status);
}

connect()
  .then((lightness) => {
    lightness.onInteraction("ask", (interaction, view) => {
      if (interaction.status !== "pending") failure = null;
      else if (view.error && !failure) failure = { message: view.error, fields: {} };
      render(lightness, interaction);
    });
  })
  .catch(fatal);
