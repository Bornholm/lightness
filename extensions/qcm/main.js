// QCM: a question with options, answered in the conversation. Uses only the
// public SDK.
import { connect } from "./lightness-sdk.js";
import { fatal, h, mount, onSubmit } from "./dom.js";

const root = /** @type {HTMLElement} */ (document.getElementById("root"));

/** @type {string | null} */
let failure = null;
/** The options ticked and not sent yet: a new rendering keeps them. @type {string[] | null} */
let draft = null;

function render(lightness, interaction) {
  const { question, choices, multiple } = interaction.request;
  const pending = interaction.status === "pending";
  const chosen = new Set(pending && draft ? draft : (interaction.response?.selected ?? []));
  const type = multiple ? "checkbox" : "radio";

  const error = failure ? h("p", { class: "error", id: "qcm-error", role: "alert" }, failure) : null;

  const options = choices.map((choice, index) =>
    h(
      "label",
      null,
      h("input", {
        type,
        name: "choice",
        value: choice.id,
        id: `choice-${index}`,
        checked: chosen.has(choice.id),
        disabled: !pending,
        "aria-describedby": error ? "qcm-error" : undefined,
      }),
      choice.label,
    ),
  );

  let status;
  if (interaction.status === "answered") {
    const labels = choices.filter((c) => chosen.has(c.id)).map((c) => c.label);
    status = h("p", { class: "status done" }, `Réponse envoyée : ${labels.join(", ")}.`);
  } else if (interaction.status === "cancelled") {
    status = h("p", { class: "status" }, "Question fermée sans réponse.");
  } else {
    status = h("p", { class: "hint", id: "qcm-hint" }, multiple ? "Plusieurs réponses possibles." : "Une seule réponse.");
  }

  const submit = h("button", { type: "submit", disabled: !pending }, "Répondre");

  const send = async () => {
    const selected = [...form.querySelectorAll("input:checked")].map((input) => /** @type {HTMLInputElement} */ (input).value);
    if (selected.length === 0) {
      failure = "Choisissez au moins une réponse.";
      render(lightness, interaction);
      root.querySelector("input")?.focus();
      return;
    }
    failure = null;
    submit.disabled = true;
    try {
      await lightness.answer(multiple ? { selected, multiple: true } : { selected });
    } catch (err) {
      failure = err.message;
      render(lightness, lightness.context.interaction ?? interaction);
      root.querySelector("input")?.focus();
    }
  };

  const form = h(
    "form",
    null,
    h("fieldset", { "aria-describedby": pending ? "qcm-hint" : undefined }, h("legend", null, question), options),
    error,
    pending ? h("div", { class: "actions" }, submit) : null,
  );

  form.addEventListener("change", () => {
    draft = [...form.querySelectorAll("input:checked")].map((input) => /** @type {HTMLInputElement} */ (input).value);
  });
  onSubmit(form, send);
  mount(root, form, status);
}

connect()
  .then((lightness) => {
    lightness.onInteraction("ask", (interaction, view) => {
      if (interaction.status !== "pending") failure = null;
      else if (view.error) failure = view.error;
      render(lightness, interaction);
    });
  })
  .catch(fatal);
