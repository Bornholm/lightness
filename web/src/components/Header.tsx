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

type Controller = ReturnType<typeof useController>;

/** What the agent does, in a few words. */
function agentLabel(c: Controller): string {
  if (!c.writer) return "Lecture seule";
  if (c.waiting) return "L'agent attend votre réponse";
  if (c.sending) return "L'agent travaille";
  return "Agent prêt";
}

/** What is saved, in a few words: the status bar says it in full. */
function saveLabel(c: Controller): string {
  switch (c.save.kind) {
    case "saved":
      return `Enregistré · révision ${c.save.revision}`;
    case "saving":
      return c.save.upload ? `Envoi : ${uploadPercent(c.save.upload)} %` : "Enregistrement…";
    case "unsaved":
      return "Non enregistré";
    case "readonly":
      return "Lecture seule";
  }
}

export function Header({ onTour }: { onTour: () => void }) {
  const c = useController();
  return (
    <header class="titlebar ws-header">
      <div class="ws-heading">
        <div class="ws-heading-line">
          <a class="brand" href="/">
            lightness
          </a>
          <span class="sep" aria-hidden="true">
            /
          </span>
          <h1 class="ws-title">{c.workspace.name}</h1>
        </div>
        {/* The narrow view has no room for the status bar while all goes
            well: this line repeats it, and the bar keeps the words for a
            screen reader. */}
        <p class="ws-sub" aria-hidden="true" data-state={c.save.kind} data-busy={c.sending ? "" : undefined}>
          <span class="dot" />
          <span class="ws-sub-text">
            {saveLabel(c)}
            {c.writer ? ` · ${agentLabel(c)}` : ""}
          </span>
        </p>
      </div>
      <div class="spacer" />
      <button type="button" class="btn ghost icon" onClick={onTour} aria-label="Visite du workspace" title="Visite du workspace">
        <Icon name="help" />
      </button>
      <a class="btn ghost icon" href={`/w/${encodeURIComponent(c.config.workspace)}/settings`} aria-label="Paramètres" title="Paramètres du workspace">
        <Icon name="sliders" />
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
  const agent = agentLabel(c);
  const model = c.currentModel;
  return (
    <footer class="statusbar" data-state={c.save.kind}>
      <SaveStatus />
      <span class="status-agent">{agent}</span>
      <div class="spacer" />
      {file && <span class="mono status-file">{file}</span>}
      <span class="status-model">{model ? model.label : "Aucun modèle"}</span>
    </footer>
  );
}
