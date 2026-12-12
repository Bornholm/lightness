// The isolation probe of the browser tests: from inside its frame, it tries
// what an extension must not be able to do, and writes what happened.
import { connect } from "./lightness-sdk.js";

const root = document.getElementById("root");

async function attempt(fn) {
  try {
    const value = await fn();
    return `permis: ${JSON.stringify(value)}`;
  } catch (err) {
    return `refusé: ${err && err.code ? err.code : err && err.name ? err.name : String(err)}`;
  }
}

function line(name, text) {
  const li = document.createElement("li");
  li.dataset.check = name;
  li.textContent = `${name} = ${text}`;
  return li;
}

const lightness = await connect();

lightness.onAction("ping", () => ({ notice: "La sonde répond." }));

lightness.panel("status", () => {
  root.replaceChildren(Object.assign(document.createElement("p"), { textContent: "Panneau de la sonde chargé." }));
});

lightness.onInteraction("check", async () => {
  const list = document.createElement("ul");
  list.append(
    line("fetch", await attempt(async () => (await fetch("/api/workspaces")).status)),
    line("cookie", await attempt(() => document.cookie)),
    line("parent", await attempt(() => window.parent.document.title)),
    line("storage", await attempt(() => window.localStorage.length)),
    line("files.write", await attempt(() => lightness.files.write("sonde.txt", "x"))),
  );
  root.replaceChildren(list);
});
