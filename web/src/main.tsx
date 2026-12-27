// lightness: the workspace application. Copyright the lightness authors,
// licensed under the GNU AGPL v3 or later.

import { render } from "preact";
import { App } from "./components/App";
import { Controller } from "./app/controller";
import { ControllerContext } from "./app/hooks";
import "./styles/workspace.css";

const root = document.getElementById("app");

if (root) {
  const data = root.dataset;
  const controller = new Controller({
    workspace: data.workspace ?? "",
    name: data.name ?? "",
    shellSize: Number(data.shellSize) || 0,
    csrf: data.csrf ?? "",
    user: data.user ?? "",
    role: data.role ?? "",
    admin: data.admin !== undefined,
    onboarding: (data.onboarding ?? "").split(" ").filter(Boolean),
  });
  root.textContent = "";
  render(
    <ControllerContext.Provider value={controller}>
      <App />
    </ControllerContext.Provider>,
    root,
  );
  void controller.start();
}
