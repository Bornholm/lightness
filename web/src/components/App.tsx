import type { ComponentChildren } from "preact";
import { useState } from "preact/hooks";
import { useController, useMediaQuery } from "../app/hooks";
import { resolvePanels } from "../lib/extensions";
import { Composer, Disclosure, Messages } from "./Chat";
import { BackgroundFrames, ExtensionPanel } from "./Extensions";
import { Files } from "./Files";
import { Header } from "./Header";
import { Terminal } from "./Terminal";

type View = "chat" | "files" | "terminal";

const VIEWS: { id: View; label: string }[] = [
  { id: "chat", label: "Conversation" },
  { id: "files", label: "Fichiers" },
  { id: "terminal", label: "Terminal" },
];

function Notice() {
  const c = useController();
  const notice = c.notice;
  if (!notice) return null;
  return (
    <div class={`notice ${notice.kind === "info" ? "" : notice.kind}`} role={notice.kind === "danger" || notice.kind === "warn" ? "alert" : "status"}>
      <span>{notice.text}</span>
      {notice.link && (
        <>
          {" "}
          <a href={notice.link.href}>{notice.link.label}</a>
        </>
      )}
      {notice.pickModel && (
        <>
          {" "}
          <button type="button" class="link-button" onClick={() => document.getElementById("model-select")?.focus()}>
            Choisir un modèle
          </button>
        </>
      )}
      <button type="button" class="btn quiet small notice-close" onClick={() => c.dismissNotice()} aria-label="Fermer le message">
        ×
      </button>
    </div>
  );
}

/** Tabs of the narrow view: one panel at a time. */
function Tabs({ view, setView }: { view: View; setView: (v: View) => void }) {
  const move = (event: KeyboardEvent) => {
    const index = VIEWS.findIndex((v) => v.id === view);
    let next = index;
    if (event.key === "ArrowRight") next = (index + 1) % VIEWS.length;
    else if (event.key === "ArrowLeft") next = (index + VIEWS.length - 1) % VIEWS.length;
    else if (event.key === "Home") next = 0;
    else if (event.key === "End") next = VIEWS.length - 1;
    else return;
    event.preventDefault();
    setView(VIEWS[next].id);
    document.getElementById(`tab-${VIEWS[next].id}`)?.focus();
  };
  return (
    <div class="ws-tabs" role="tablist" aria-label="Vues du workspace" onKeyDown={move}>
      {VIEWS.map((v) => (
        <button
          key={v.id}
          id={`tab-${v.id}`}
          type="button"
          role="tab"
          aria-selected={view === v.id}
          aria-controls={`panel-${v.id}`}
          tabIndex={view === v.id ? 0 : -1}
          onClick={() => setView(v.id)}
        >
          {v.label}
        </button>
      ))}
    </div>
  );
}

export function App() {
  const c = useController();
  const narrow = useMediaQuery("(max-width: 720px)");
  const [view, setView] = useState<View>("chat");

  if (c.phase === "loading") {
    return (
      <div class="ws-loading" role="status" aria-live="polite">
        <p>{c.loadStep}</p>
      </div>
    );
  }
  if (c.phase === "failed") {
    return (
      <div class="ws-loading">
        <div class="notice danger" role="alert">
          <p>Le workspace n'a pas pu s'ouvrir : {c.loadError}</p>
          <p>
            <a href="/">Revenir à mes workspaces</a> ou <a href={window.location.pathname}>réessayer</a>.
          </p>
        </div>
      </div>
    );
  }

  // Panels of the extensions: in place of a panel of the kernel, or added
  // to a slot. The kernel's panel comes back if the extension fails.
  const slots = resolvePanels(c.extensions);
  const slot = (name: "files" | "terminal", core: ComponentChildren) => (
    <>
      {slots[name].replace ? <ExtensionPanel entry={slots[name].replace} fallback={core} /> : core}
      {slots[name].extra.map((entry) => (
        <ExtensionPanel key={`${entry.extension.id}/${entry.panel.id}`} entry={entry} />
      ))}
    </>
  );
  const side = [...(slots.side.replace ? [slots.side.replace] : []), ...slots.side.extra];

  const panel = (id: View) =>
    narrow
      ? { id: `panel-${id}`, role: "tabpanel" as const, "aria-labelledby": `tab-${id}`, hidden: view !== id }
      : { id: `panel-${id}` };

  return (
    <div class="ws" data-narrow={narrow ? "true" : undefined}>
      <a class="skip" href="#composer">
        Aller au message
      </a>
      <Header />
      {narrow && <Tabs view={view} setView={setView} />}
      <div class="ws-body">
        <div class="ws-chat" {...panel("chat")}>
          <main class="ws-chat-main" aria-label="Conversation">
            <Notice />
            <Messages />
            <Composer />
            <Disclosure />
          </main>
        </div>
        <aside class="ws-side" aria-label="Fichiers et terminal" hidden={narrow && view === "chat"}>
          <div class="ws-side-files" {...panel("files")}>
            {slot("files", <Files />)}
          </div>
          <div class="ws-side-terminal" {...panel("terminal")}>
            {slot("terminal", <Terminal />)}
          </div>
          {side.length > 0 && (
            <div class="ws-side-extensions">
              {side.map((entry) => (
                <ExtensionPanel key={`${entry.extension.id}/${entry.panel.id}`} entry={entry} />
              ))}
            </div>
          )}
        </aside>
      </div>
      <BackgroundFrames />
    </div>
  );
}
