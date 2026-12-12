import { useController } from "../app/hooks";
import { ExtensionMenu } from "./Extensions";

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
          Enregistrement…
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
          <button type="button" class="btn quiet small" onClick={() => c.retrySave()}>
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
          <button type="button" class="btn quiet small" onClick={() => void c.takeOver()}>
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

export function Header() {
  const c = useController();
  const models = c.models;
  const selected = c.workspace.model_id;
  const known = models.some((m) => m.id === selected);

  return (
    <header class="ws-header">
      <a class="brand" href="/">
        lightness
      </a>
      <span class="sep" aria-hidden="true">
        /
      </span>
      <h1 class="ws-title">{c.workspace.name}</h1>
      <label class="model-pick">
        Modèle
        <select
          id="model-select"
          value={known ? selected : ""}
          aria-invalid={c.notice?.pickModel ? "true" : undefined}
          onChange={(e) => void c.selectModel((e.target as HTMLSelectElement).value)}
        >
          {!known && <option value="">{selected ? "Modèle indisponible, choisissez-en un" : "Choisir un modèle"}</option>}
          {models.map((m) => (
            <option key={m.id} value={m.id}>
              {m.label} · {m.provider_name}
              {m.auth_mode === "user_token" ? (m.linked ? " (mon compte)" : " (compte à relier)") : ""}
            </option>
          ))}
        </select>
      </label>
      <div class="spacer" />
      <ExtensionMenu />
      <SaveStatus />
      <button type="button" class="btn danger" onClick={() => void c.stop()} disabled={!c.canStop || c.stopping} aria-describedby="stop-hint">
        {c.stopping ? "Arrêt…" : "Stop"}
      </button>
      <span id="stop-hint" class="sr-only">
        Arrête le tour en cours et le script qui tourne. Ce qu'un script interrompu a écrit n'est pas enregistré.
      </span>
      <a class="account" href={`/w/${encodeURIComponent(c.config.workspace)}/settings`} aria-label={`Paramètres du workspace, compte de ${c.config.user}`} title="Paramètres du workspace">
        {initials(c.config.user)}
      </a>
    </header>
  );
}
