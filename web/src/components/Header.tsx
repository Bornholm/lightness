import { useEffect, useState } from "preact/hooks";
import { useController } from "../app/hooks";
import { currentTheme, watchTheme } from "../lib/theme";
import { uploadPercent } from "../lib/publisher";
import { formatSize } from "./Files";
import { Icon } from "./Icon";

function initials(name: string): string {
  const parts = name.replace(/@.*/, "").split(/[\s._-]+/).filter(Boolean);
  return (parts.slice(0, 2).map((p) => p[0]!.toUpperCase()).join("") || "?").slice(0, 2);
}

export function SaveStatus() {
  const c = useController();
  const state = c.save;
  let content;
  switch (state.kind) {
    case "saved":
      content = (
        <span class="save save-ok">
          <span class="dot" aria-hidden="true" />
          Enregistré · révision {state.revision}
        </span>
      );
      break;
    case "saving":
      content = (
        <span class="save save-busy">
          <span class="dot" aria-hidden="true" />
          {state.upload
            ? `Envoi de ${state.upload.path.slice(state.upload.path.lastIndexOf("/") + 1)} : ${uploadPercent(state.upload)} % (${formatSize(state.upload.sent)} sur ${formatSize(state.upload.total)})`
            : "Enregistrement…"}
        </span>
      );
      break;
    case "unsaved":
      content = (
        <span class="save save-bad">
          <span class="dot" aria-hidden="true" />
          <span>
            Non enregistré : <span class="save-reason">{state.reason}</span>
          </span>
          <button type="button" class="status-button" onClick={() => c.retrySave()}>
            Réessayer
          </button>
        </span>
      );
      break;
    case "readonly":
      content = (
        <span class="save save-ro">
          <span class="dot" aria-hidden="true" />
          Lecture seule
          <button type="button" class="status-button" onClick={() => void c.takeOver()}>
            Reprendre l'écriture ici
          </button>
        </span>
      );
      break;
  }
  return (
    <div role="status" aria-live="polite" class="save-wrap" data-save={state.kind}>
      {content}
    </div>
  );
}

/** The switch between the light and the dark theme: theme.js does the work. */
export function ThemeToggle() {
  const [theme, setTheme] = useState(currentTheme());
  useEffect(() => watchTheme(setTheme), []);
  const label = theme === "dark" ? "Passer au thème clair" : "Passer au thème sombre";
  return (
    <button type="button" class="btn ghost icon theme-toggle" data-theme-toggle aria-label={label} title={label}>
      <Icon name={theme === "dark" ? "sun" : "moon"} />
    </button>
  );
}

export function Header() {
  const c = useController();
  return (
    <header class="titlebar ws-header">
      <a class="brand" href="/">
        lightness
      </a>
      <span class="sep" aria-hidden="true">
        /
      </span>
      <h1 class="ws-title">{c.workspace.name}</h1>
      <div class="spacer" />
      <button type="button" class="btn danger small" onClick={() => void c.stop()} disabled={!c.canStop || c.stopping} aria-describedby="stop-hint">
        {c.stopping ? "Arrêt…" : "Stop"}
      </button>
      <span id="stop-hint" class="sr-only">
        Arrête le tour en cours et le script qui tourne. Ce qu'un script interrompu a écrit n'est pas enregistré.
      </span>
      <a class="btn quiet small" href={`/w/${encodeURIComponent(c.config.workspace)}/settings`}>
        Paramètres
      </a>
      <ThemeToggle />
      <a class="account" href={`/w/${encodeURIComponent(c.config.workspace)}/settings`} aria-label={`Paramètres du workspace, compte de ${c.config.user}`} title="Paramètres du workspace">
        {initials(c.config.user)}
      </a>
    </header>
  );
}

/** The bar under the page: what is saved, what the agent does, the model. */
export function StatusBar({ file }: { file: string | null }) {
  const c = useController();
  let agent = "Agent prêt";
  if (!c.writer) agent = "Lecture seule";
  else if (c.waiting) agent = "L'agent attend votre réponse";
  else if (c.sending) agent = "L'agent travaille";
  const model = c.currentModel;
  return (
    <footer class="statusbar" data-state={c.save.kind}>
      <SaveStatus />
      <span>{agent}</span>
      <div class="spacer" />
      {file && <span class="mono status-file">{file}</span>}
      <span>{model ? model.label : "Aucun modèle"}</span>
    </footer>
  );
}
