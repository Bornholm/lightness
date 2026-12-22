import type { ComponentChildren } from "preact";
import { useEffect, useLayoutEffect, useMemo, useRef, useState } from "preact/hooks";
import { useController, useMediaQuery } from "../app/hooks";
import { resolvePanels } from "../lib/extensions";
import { Composer, Messages } from "./Chat";
import { BackgroundFrames, ExtensionPanel, ExtensionsView } from "./Extensions";
import { type Anchor, Editors, Files } from "./Files";
import { Header, StatusBar } from "./Header";
import { Icon, type IconName } from "./Icon";
import { MarkdownFilesContext } from "./Markdown";
import { ImageCache } from "../lib/imagecache";
import { Splitter } from "./Splitter";
import { Terminal } from "./Terminal";
import { Tour } from "./Tour";
import type { TourView } from "../lib/tour";

type View = "chat" | "files" | "terminal" | "extensions";

const VIEWS: { id: View; label: string; icon: IconName }[] = [
  { id: "chat", label: "Conversation", icon: "chat" },
  { id: "files", label: "Fichiers", icon: "files" },
  { id: "terminal", label: "Terminal", icon: "terminal" },
  { id: "extensions", label: "Extensions", icon: "extensions" },
];

function Notice() {
  const c = useController();
  const notice = c.notice;
  if (!notice) return null;
  return (
    <div class={`notice ${notice.kind === "info" ? "" : notice.kind}`} role={notice.kind === "danger" || notice.kind === "warn" ? "alert" : "status"}>
      <span>{notice.text}</span>
      {notice.commands && (
        <dl class="command-help">
          {notice.commands.map((command) => (
            <div key={command.name}>
              <dt>
                /{command.name}
                {command.hint ? ` ${command.hint}` : ""}
              </dt>
              <dd>{command.description}</dd>
            </div>
          ))}
        </dl>
      )}
      {notice.link && (
        <>
          {" "}
          <a href={notice.link.href}>{notice.link.label}</a>
        </>
      )}
      {notice.confirmRemovals && c.writer && (
        <>
          {" "}
          <button type="button" class="link-button" onClick={() => void c.syncFolder(true)}>
            Supprimer ces {notice.confirmRemovals} fichiers ici aussi
          </button>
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
      <button type="button" class="btn ghost icon notice-close" onClick={() => c.dismissNotice()} aria-label="Fermer le message">
        <Icon name="close" />
      </button>
    </div>
  );
}

/** Tabs of the narrow view, under the content: one view at a time. */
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
    <div class="activity ws-tabs" data-tour="views" role="tablist" aria-label="Vues du workspace" onKeyDown={move}>
      {VIEWS.map((v) => (
        <button
          key={v.id}
          id={`tab-${v.id}`}
          class="activity-item"
          type="button"
          role="tab"
          aria-selected={view === v.id}
          aria-controls={`panel-${v.id}`}
          tabIndex={view === v.id ? 0 : -1}
          onClick={() => setView(v.id)}
        >
          <Icon name={v.icon} size={22} />
          <span class="activity-label">{v.label}</span>
        </button>
      ))}
    </div>
  );
}

/**
 * The sizes someone gave to the parts of the wide view, in pixels: the width
 * of the side column, the height of the terminal in it, and the width of the
 * conversation beside an open file. A part without a size has the one the
 * page chooses.
 */
interface Layout {
  side?: number;
  terminal?: number;
  chat?: number;
}

/** Where the browser remembers these sizes. */
const LAYOUT_KEY = "lightness.layout";

function savedLayout(): Layout {
  const layout: Layout = {};
  try {
    const saved = JSON.parse(localStorage.getItem(LAYOUT_KEY) ?? "{}") as Record<string, unknown>;
    for (const part of ["side", "terminal", "chat"] as const) {
      const px = saved?.[part];
      if (typeof px === "number" && Number.isFinite(px) && px > 0) layout[part] = px;
    }
  } catch {
    // Without storage, or with something else in it, the page chooses.
  }
  return layout;
}

/** Where the browser remembers that the terminal was unfolded. */
const TERMINAL_KEY = "lightness.terminal";

function terminalWasOpen(): boolean {
  try {
    return localStorage.getItem(TERMINAL_KEY) === "open";
  } catch {
    return false;
  }
}

/**
 * What the wide view shows. The conversation is the place of work: it takes
 * the room. The side column holds the files or the extensions, and under
 * them the terminal, folded until someone asks for it.
 */
interface Shown {
  side: "files" | "extensions" | null;
  terminal: boolean;
  chat: boolean;
}

/** The activity bar of the wide view: each button shows or hides a part. */
function Activity({ shown, toggle }: { shown: Shown; toggle: (view: View) => void }) {
  const c = useController();
  const pressed = (view: View) => (view === "chat" ? shown.chat : view === "terminal" ? shown.terminal : shown.side === view);
  return (
    <nav class="activity ws-activity" aria-label="Vues du workspace">
      <div class="activity-group" data-tour="views">
        {VIEWS.map((v) => (
          <button key={v.id} type="button" class="activity-item" aria-pressed={pressed(v.id)} title={v.label} onClick={() => toggle(v.id)}>
            <Icon name={v.icon} size={22} />
            <span class="activity-label">{v.label}</span>
          </button>
        ))}
      </div>
      <div class="activity-group">
        {c.config.admin && (
          <a class="activity-item" href="/admin/affiliations" title="Administration">
            <Icon name="sliders" size={22} />
            <span class="activity-label">Administration</span>
          </a>
        )}
        <a class="activity-item" href="/" title="Mes workspaces">
          <Icon name="home" size={22} />
          <span class="activity-label">Mes workspaces</span>
        </a>
        <form method="post" action="/logout" class="activity-logout">
          <input type="hidden" name="_csrf" value={c.config.csrf} />
          <button type="submit" class="activity-item" aria-label="Se déconnecter" title="Se déconnecter">
            <Icon name="logout" size={22} />
          </button>
        </form>
      </div>
    </nav>
  );
}

export function App() {
  const c = useController();
  const narrow = useMediaQuery("(max-width: 720px)");
  const [view, setView] = useState<View>("chat");
  // The side bar opens on its own only where it leaves room for the rest.
  const [shown, setShown] = useState<Shown>(() => ({
    side: typeof matchMedia === "function" && matchMedia("(min-width: 1100px)").matches ? "files" : null,
    terminal: terminalWasOpen(),
    chat: true,
  }));
  // Written with the render, not after the paint: a reload right after the
  // click finds it.
  useLayoutEffect(() => {
    try {
      localStorage.setItem(TERMINAL_KEY, shown.terminal ? "open" : "folded");
    } catch {
      // Without storage the terminal is folded again at the next load.
    }
  }, [shown.terminal]);
  const [layout, setLayout] = useState<Layout>(savedLayout);
  useEffect(() => {
    try {
      localStorage.setItem(LAYOUT_KEY, JSON.stringify(layout));
    } catch {
      // Without storage the sizes last as long as the page.
    }
  }, [layout]);
  const bodyRef = useRef<HTMLDivElement>(null);
  const sideRef = useRef<HTMLElement>(null);
  const terminalRef = useRef<HTMLDivElement>(null);
  const chatRef = useRef<HTMLDivElement>(null);
  const [open, setOpen] = useState<string[]>([]);
  const [active, setActive] = useState<string | null>(null);

  // A file that is gone, renamed or removed, closes its tab.
  const paths = c.phase === "ready" ? c.files().filter((f) => !f.dir).map((f) => f.path).join("\n") : "";
  useEffect(() => {
    const known = new Set(paths.split("\n"));
    setOpen((list) => (list.every((p) => known.has(p)) ? list : list.filter((p) => known.has(p))));
    setActive((path) => (path && !known.has(path) ? null : path));
  }, [paths]);

  // Markdown, in the messages and the files, shows the images of the
  // workspace and opens the files it links to. The controller is made once
  // for the page (main.tsx), so these values are too: a new one would read
  // every image again. open goes through a ref to the latest render.
  const openFromMarkdown = useRef((_path: string, _fragment?: string) => {});
  const images = useMemo(() => new ImageCache((path) => c.readBytes(path)), [c]);
  const markdownFiles = useMemo(
    () => ({
      version: (path: string) => c.fileVersion(path).data,
      image: (path: string, version: string) => images.get(path, version),
      cachedImage: (path: string, version: string) => images.cached(path, version),
      holdImage: (url: string) => images.hold(url),
      releaseImage: (url: string) => images.release(url),
      open: (path: string, fragment?: string) => openFromMarkdown.current(path, fragment),
      kinds: () => new Map(c.files().map((f) => [f.path, f.dir ? ("dir" as const) : ("file" as const)])),
    }),
    [c, images],
  );
  // The heading a link from Markdown asked for, in the file it opened. n
  // tells a second click on the same link from the first.
  const [anchor, setAnchor] = useState<Anchor | null>(null);
  // Counts the requests: openFile resets the anchor, not this.
  const anchorSeq = useRef(0);

  // The tour opens on its own the first time the user enters a workspace.
  // It shows the parts it speaks of, and puts the page back when it ends.
  const [touring, setTouring] = useState(false);
  const beforeTour = useRef<{ shown: Shown; view: View } | null>(null);
  const startTour = () => {
    if (touring) return;
    beforeTour.current = { shown, view };
    setTouring(true);
  };
  useEffect(() => {
    if (c.phase === "ready" && c.stepLeft("tour")) startTour();
  }, [c.phase]);
  const showForTour = (part: TourView) => {
    setView(part);
    setShown((s) => {
      if (part === "chat") return { ...s, chat: true };
      return part === "files" ? { ...s, side: "files" } : { ...s, terminal: true };
    });
  };
  const endTour = () => {
    setTouring(false);
    c.stepDone("tour");
    if (beforeTour.current) {
      setShown(beforeTour.current.shown);
      setView(beforeTour.current.view);
    }
  };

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

  const openFile = (path: string) => {
    setOpen((list) => (list.includes(path) ? list : [...list, path]));
    setActive(path);
    c.stepDone("file");
    // A request of a link is for the link only.
    setAnchor(null);
  };
  openFromMarkdown.current = (path: string, fragment?: string) => {
    openFile(path);
    // Shown on its preview, with the focus, at the heading if one is named.
    setAnchor({ path, fragment: fragment ?? "", n: ++anchorSeq.current });
    if (narrow) setView("files");
  };
  const closeFile = (path: string) => {
    setAnchor((a) => (a?.path === path ? null : a));
    const rest = open.filter((p) => p !== path);
    setOpen(rest);
    if (active === path) setActive(narrow ? null : (rest[rest.length - 1] ?? null));
  };
  // In the wide view an open file is always shown; in the narrow one the
  // list of the files comes back until a file is picked again.
  const file = active ?? (narrow ? null : (open[open.length - 1] ?? null));

  const toggle = (id: View) =>
    setShown((s) => {
      if (id === "files" || id === "extensions") return { ...s, side: s.side === id ? null : id };
      return id === "terminal" ? { ...s, terminal: !s.terminal } : { ...s, chat: !s.chat };
    });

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

  // The conversation only leaves the room to an open file: without one it
  // stays, whatever was asked.
  const chatShown = shown.chat || open.length === 0;

  // The same tree serves both views, so that the frames of the extensions
  // are never moved: only what is hidden changes.
  const hide = {
    files: narrow ? view !== "files" || file !== null : shown.side !== "files",
    extensions: narrow ? view !== "extensions" : shown.side !== "extensions",
    editor: narrow ? view !== "files" || file === null : open.length === 0,
    // In the wide view the terminal keeps its title in the side column
    // when the files or the extensions are shown, and only its body folds.
    terminal: narrow ? view !== "terminal" : shown.side === null && !shown.terminal,
    terminalBody: !narrow && !shown.terminal,
    chat: narrow ? view !== "chat" : !chatShown,
  };
  // The sizes apply to the wide view only, and each one where the part has
  // a neighbour to take the room from.
  const width = (el: { current: HTMLElement | null }) => el.current?.getBoundingClientRect().width ?? 0;
  const height = (el: { current: HTMLElement | null }) => el.current?.getBoundingClientRect().height ?? 0;
  const resize = (part: keyof Layout) => ({
    onSize: (px: number) => setLayout((l) => ({ ...l, [part]: px })),
    onReset: () => setLayout((l) => ({ ...l, [part]: undefined })),
  });
  const sized = {
    side: !narrow,
    terminal: !narrow && !hide.terminalBody && !(hide.files && hide.extensions),
    chat: !narrow && !hide.editor && !hide.chat,
  };
  const panel = (id: View) => (narrow ? { id: `panel-${id}`, role: "tabpanel" as const, "aria-labelledby": `tab-${id}` } : { id: `panel-${id}` });

  return (
    <MarkdownFilesContext.Provider value={markdownFiles}>
    <div class="ws" data-narrow={narrow ? "true" : undefined}>
      <a class="skip" href="#composer">
        Aller au message
      </a>
      <Header onTour={startTour} />
      {narrow ? <Tabs view={view} setView={setView} /> : <Activity shown={{ ...shown, chat: chatShown }} toggle={toggle} />}
      <div class="ws-body" ref={bodyRef}>
        {/* Focusable with the extensions: the bar scrolls, and their panels are
            frames the keyboard would otherwise not scroll to. */}
        <aside
          class="ws-side"
          ref={sideRef}
          aria-label="Fichiers, extensions et terminal"
          style={sized.side && layout.side ? { width: `${layout.side}px` } : undefined}
          hidden={hide.files && hide.extensions && hide.terminal}
        >
          <div class="ws-side-files" data-tour="files" {...panel("files")} hidden={hide.files}>
            {slot("files", <Files active={file} onOpen={openFile} />)}
          </div>
          {/* Focusable: the panels of the extensions are frames the keyboard
              would otherwise not scroll to. */}
          <div class="ws-side-extensions" {...panel("extensions")} tabIndex={hide.extensions ? undefined : 0} hidden={hide.extensions}>
            <ExtensionsView side={side} />
          </div>
          <div
            class="ws-side-terminal"
            data-tour="terminal"
            ref={terminalRef}
            data-open={hide.terminalBody ? undefined : "true"}
            style={sized.terminal && layout.terminal ? { flex: `0 0 ${layout.terminal}px` } : undefined}
            {...panel("terminal")}
            hidden={hide.terminal}
          >
            {sized.terminal && (
              <Splitter label="Hauteur du terminal" edge="top" size={() => height(terminalRef)} limits={() => [120, height(sideRef) - 96]} {...resize("terminal")} />
            )}
            {!narrow && (
              <button type="button" class="side-fold" aria-expanded={shown.terminal} aria-controls="terminal-body" onClick={() => toggle("terminal")}>
                <Icon name="chevron" size={14} />
                <span>Terminal</span>
              </button>
            )}
            <div id="terminal-body" class="ws-side-terminal-body" hidden={hide.terminalBody}>
              {slot("terminal", <Terminal narrow={narrow} />)}
            </div>
          </div>
          {sized.side && <Splitter label="Largeur de la colonne des fichiers" edge="right" size={() => width(sideRef)} limits={() => [200, width(bodyRef) - 360]} {...resize("side")} />}
        </aside>
        <div class="ws-center" hidden={hide.editor}>
          <div class="ws-editor">
            <Editors open={open} active={file} anchor={anchor} narrow={narrow} onActivate={setActive} onClose={closeFile} onBack={() => setActive(null)} />
          </div>
        </div>
        <div class="ws-chat" ref={chatRef} style={sized.chat && layout.chat ? { flex: `0 1 ${layout.chat}px` } : undefined} {...panel("chat")} hidden={hide.chat}>
          {sized.chat && (
            <Splitter
              label="Largeur de la conversation"
              edge="left"
              size={() => width(chatRef)}
              limits={() => [320, width(bodyRef) - (sideRef.current?.hidden ? 0 : width(sideRef)) - 240]}
              {...resize("chat")}
            />
          )}
          <main class="ws-chat-main" aria-label="Conversation">
            <Notice />
            <Messages />
            <Composer />
          </main>
        </div>
      </div>
      <StatusBar file={file} />
      <BackgroundFrames />
      {touring && <Tour narrow={narrow} show={showForTour} onEnd={endTour} />}
    </div>
    </MarkdownFilesContext.Provider>
  );
}
