import { useEffect, useRef, useState } from "preact/hooks";
import { useController } from "../app/hooks";
import { currentTheme, watchTheme } from "../lib/theme";
import { uploadPercent } from "../lib/publisher";
import { formatSize } from "./Files";
import { Icon } from "./Icon";
import { ShareDialog } from "./Share";

function initials(name: string): string {
  const parts = name.replace(/@.*/, "").split(/[\s._-]+/).filter(Boolean);
  return (parts.slice(0, 2).map((p) => p[0]!.toUpperCase()).join("") || "?").slice(0, 2);
}

function themeLabel(theme: string): string {
  return theme === "dark" ? "Passer au thème clair" : "Passer au thème sombre";
}

/** The switch between the light and the dark theme: theme.js does the work. */
export function ThemeToggle() {
  const [theme, setTheme] = useState(currentTheme());
  useEffect(() => watchTheme(setTheme), []);
  const label = themeLabel(theme);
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

/** What is saved, in a few words. */
function saveLabel(c: Controller): string {
  switch (c.save.kind) {
    case "saved":
      return `Enregistré · révision ${c.save.revision}`;
    case "saving":
      return c.save.upload
        ? `Envoi de ${c.save.upload.path.slice(c.save.upload.path.lastIndexOf("/") + 1)} : ${uploadPercent(c.save.upload)} % (${formatSize(c.save.upload.sent)} sur ${formatSize(c.save.upload.total)})`
        : "Enregistrement…";
    case "unsaved":
      return "Non enregistré";
    case "readonly":
      return "Lecture seule";
  }
}

/** Under the title, or beside it: what is saved, and what the agent does. */
function Status() {
  const c = useController();
  const tone = c.save.kind === "unsaved" || c.save.kind === "readonly" ? c.save.kind : c.waiting ? "waiting" : c.sending || c.save.kind === "saving" ? "busy" : "idle";
  return (
    <p class="ws-status" data-tone={tone}>
      <span class="dot" aria-hidden="true" />
      {/* The band under the header announces these two itself. */}
      <span role="status" aria-live={c.save.kind === "unsaved" || c.save.kind === "readonly" ? "off" : "polite"} data-save={c.save.kind}>
        {saveLabel(c)}
      </span>
      {c.writer && <span class="status-agent">{agentLabel(c)}</span>}
    </p>
  );
}

/**
 * The band under the header, when the work is not saved or cannot be: it
 * says why, and has the button that gets out of it.
 */
export function SaveBanner() {
  const c = useController();
  const state = c.save;
  if (state.kind === "unsaved")
    return (
      <div class="ws-banner danger" role="alert">
        <span>
          Non enregistré : <span class="save-reason">{state.reason}</span>
        </span>
        <button type="button" class="btn" onClick={() => c.retrySave()}>
          Réessayer
        </button>
      </div>
    );
  if (state.kind === "readonly")
    return (
      <div class="ws-banner warn" role="alert">
        <span>{state.reason ?? "Un autre onglet écrit dans ce workspace. Celui-ci est en lecture seule."}</span>
        <button type="button" class="btn" onClick={() => void c.takeOver()}>
          Reprendre l'écriture ici
        </button>
      </div>
    );
  return null;
}

/** The menu of the narrow view: a sheet at the bottom of the page. */
function WorkspaceMenu({ onTour, onShare }: { onTour: () => void; onShare?: () => void }) {
  const c = useController();
  const [theme, setTheme] = useState(currentTheme());
  useEffect(() => watchTheme(setTheme), []);
  const sheet = useRef<HTMLDialogElement>(null);
  const close = () => sheet.current?.close();
  const settings = `/w/${encodeURIComponent(c.config.workspace)}/settings`;
  return (
    <>
      <button type="button" class="btn ghost icon" aria-label="Menu du workspace" aria-haspopup="dialog" onClick={() => sheet.current?.showModal()}>
        <Icon name="more" size={20} />
      </button>
      <dialog class="layer" ref={sheet} aria-labelledby="ws-menu-title" onClick={(e) => e.target === sheet.current && close()}>
        <div class="layer-form">
          <div class="layer-head">
            <h2 id="ws-menu-title">Workspace</h2>
            <button type="button" class="btn ghost icon" aria-label="Fermer" onClick={close}>
              <Icon name="close" />
            </button>
          </div>
          <div class="menu-sheet">
            <a class="menu-entry" href={settings}>
              <Icon name="sliders" size={20} />
              <span>Paramètres</span>
            </a>
            {onShare && (
              <button
                type="button"
                class="menu-entry"
                onClick={() => {
                  close();
                  onShare();
                }}
              >
                <Icon name="share" size={20} />
                <span>Partager la conversation</span>
              </button>
            )}
            <a class="menu-entry" href={`${c.api.base}/export.zip`} download onClick={close}>
              <Icon name="download" size={20} />
              <span>Exporter en zip</span>
            </a>
            <button
              type="button"
              class="menu-entry"
              onClick={() => {
                // Closed first: the tour gives the focus back to what had it.
                close();
                onTour();
              }}
            >
              <Icon name="help" size={20} />
              <span>Visite du workspace</span>
            </button>
            <button type="button" class="menu-entry" data-theme-toggle>
              <Icon name={theme === "dark" ? "sun" : "moon"} size={20} />
              <span>{themeLabel(theme)}</span>
            </button>
            <a class="menu-entry" href="/account">
              <Icon name="user" size={20} />
              <span>Compte</span>
            </a>
          </div>
        </div>
      </dialog>
    </>
  );
}

export function Header({ narrow, onTour }: { narrow: boolean; onTour: () => void }) {
  const c = useController();
  const [sharing, setSharing] = useState(false);
  const onShare = c.sharing.conversation ? () => setSharing(true) : undefined;
  return (
    <header class="ws-header">
      <a class="btn ghost icon" href="/" aria-label="Mes workspaces" title="Mes workspaces">
        <Icon name="back" size={20} />
      </a>
      <div class="ws-heading">
        <h1 class="ws-title" title={c.workspace.name}>
          {c.workspace.name}
        </h1>
        <Status />
      </div>
      {narrow ? (
        <WorkspaceMenu onTour={onTour} onShare={onShare} />
      ) : (
        <>
          {onShare && (
            <button type="button" class="btn ghost icon" onClick={onShare} aria-label="Partager la conversation" title="Partager la conversation">
              <Icon name="share" />
            </button>
          )}
          <button type="button" class="btn ghost icon" onClick={onTour} aria-label="Visite du workspace" title="Visite du workspace">
            <Icon name="help" />
          </button>
          <a class="btn ghost icon" href={`/w/${encodeURIComponent(c.config.workspace)}/settings`} aria-label="Paramètres" title="Paramètres du workspace">
            <Icon name="sliders" />
          </a>
          <ThemeToggle />
          <a class="avatar" href="/account" aria-label={`Compte de ${c.config.user}`} title="Compte">
            {initials(c.config.user)}
          </a>
        </>
      )}
      {sharing && <ShareDialog target={{ kind: "conversation" }} onClose={() => setSharing(false)} />}
    </header>
  );
}
