// An example of a fourth kind of block, built with the public SDK only. It
// shows that a team adds a block without changing the kernel: see README.md.
import { connect } from "./lightness-sdk.js";

const root = document.getElementById("root");

function el(tag, props = {}, ...children) {
  const node = Object.assign(document.createElement(tag), props);
  node.append(...children.filter((c) => c !== null && c !== undefined));
  return node;
}

let error = "";
// What is chosen and typed and not sent yet: a new rendering keeps it.
const draft = { score: undefined, comment: "" };

function render(lightness, interaction) {
  const { question, low, high } = interaction.request;
  const pending = interaction.status === "pending";
  const score = pending ? draft.score : interaction.response?.score;

  const scale = el("div", { className: "scale" });
  for (let value = 1; value <= 5; value++) {
    const input = el("input", { type: "radio", name: "score", value: String(value), checked: score === value, disabled: !pending });
    scale.append(el("label", { title: `${value} sur 5` }, input, el("span", {}, String(value))));
  }

  const comment = el("textarea", { name: "comment", disabled: !pending, value: (pending ? draft.comment : interaction.response?.comment) ?? "" });
  const send = async () => {
    const checked = form.querySelector("input[name=score]:checked");
    if (!checked) {
      error = "Choisissez une note.";
      return render(lightness, interaction);
    }
    const response = { score: Number(checked.value) };
    if (comment.value.trim()) response.comment = comment.value.trim();
    try {
      await lightness.answer(response);
      error = "";
    } catch (err) {
      error = err.message;
      render(lightness, interaction);
    }
  };

  const form = el(
    "form",
    {},
    el("fieldset", {}, el("legend", {}, question), scale, low || high ? el("p", { className: "ends" }, `1 : ${low ?? "le moins"} · 5 : ${high ?? "le plus"}`) : null),
    el("label", { className: "comment" }, "Commentaire (facultatif)", comment),
    error ? el("p", { className: "error", role: "alert" }, error) : null,
    pending ? el("button", { type: "button", onclick: send }, "Noter") : el("p", { className: "done" }, interaction.status === "answered" ? `Note envoyée : ${score} sur 5.` : "Demande fermée sans réponse."),
  );
  form.addEventListener("change", () => {
    const checked = form.querySelector("input[name=score]:checked");
    draft.score = checked ? Number(checked.value) : undefined;
  });
  comment.addEventListener("input", () => {
    draft.comment = comment.value;
  });
  root.replaceChildren(form);
}

const lightness = await connect();
lightness.onInteraction("ask", (interaction) => render(lightness, interaction));
