// The frames of the Web extensions, and what the kernel shows when an
// extension is missing or does not answer (EXT-03, EXT-05). See
// lib/extensions.ts for the protocol and the choice of frames.

import { useEffect, useLayoutEffect, useRef, useState } from "preact/hooks";
import type { ComponentChildren } from "preact";
import { useController } from "../app/hooks";
import { entries, FrameReveal, has, localTool, needsBackground, type FrameContext, type FrameHandle, type PanelRef } from "../lib/extensions";
import type { ExtensionInfo, Interaction } from "../lib/types";

interface FrameProps {
  extension: ExtensionInfo;
  context: FrameContext;
  title: string;
  /** Called when the extension did not render in time. */
  onTimeout?(): void;
  onReady?(): void;
  /** The interaction the frame shows: a change is sent to the frame. */
  interaction?: Interaction;
  /**
   * For a viewer: what changes when the file it shows changes or a revision
   * is published. A change sends the event "file" to the frame.
   */
  fileVersion?: unknown[];
  /** Hides the frame without taking it out of the page, which would load it again. */
  hidden?: boolean;
  class?: string;
}

/** One sandboxed frame of an extension. Never allow-same-origin. */
export function ExtensionFrame({ extension, context, title, onTimeout, onReady, interaction, fileVersion, hidden, class: className }: FrameProps) {
  const c = useController();
  const frame = useRef<HTMLIFrameElement>(null);
  const handle = useRef<FrameHandle | null>(null);
  // A viewer fills the area it is given: it has no height of its own.
  const fill = context.mode === "viewer";
  const [height, setHeight] = useState(context.mode === "background" ? 0 : 80);
  // Hidden, though laid out, until its height settled: see FrameReveal.
  const [revealed, setRevealed] = useState(context.mode === "background");

  // Registered while the frame is inserted, before any message of its page
  // can be handled: a deferred effect would let a cached page say hello
  // to a host that does not know it yet.
  useLayoutEffect(() => {
    const win = frame.current?.contentWindow;
    if (!win) return;
    // A new address loads the frame again: it hides and sizes like a new one.
    setRevealed(context.mode === "background");
    setHeight(context.mode === "background" ? 0 : 80);
    const reveal = new FrameReveal(() => setRevealed(true));
    const registered = c.host.register(win, extension, context, {
      onReady: () => {
        reveal.ready();
        onReady?.();
      },
      onResize: (value) => {
        setHeight(value);
        reveal.resized();
      },
      onTimeout,
      awaitsLoad: true,
    });
    handle.current = registered;
    return () => {
      reveal.dispose();
      registered.dispose();
      handle.current = null;
    };
    // The frame is registered once per address: a new version is a new frame.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [extension.url]);

  // A request that changed (answered, cancelled) is sent to its frame.
  const signature = interaction ? `${interaction.status}:${JSON.stringify(interaction.response ?? null)}` : "";
  const first = useRef(true);
  useEffect(() => {
    if (first.current) {
      first.current = false;
      return;
    }
    if (!interaction || !handle.current) return;
    handle.current.update({ interaction });
    handle.current.event("interaction", interaction);
  }, [signature]);

  // The file of a viewer changed, or a revision was published.
  const firstFile = useRef(true);
  useEffect(() => {
    if (firstFile.current) {
      firstFile.current = false;
      return;
    }
    if (!handle.current) return;
    if (context.mode === "panel") {
      // A panel that reads the files learns that they changed.
      if (has(extension, "files.read")) handle.current.event("files", null);
      return;
    }
    if (!context.viewer) return;
    handle.current.update({ viewer: context.viewer });
    handle.current.event("file", { path: context.viewer.path });
  }, fileVersion ?? []);

  // The frame stays where it is in the tree: moving it would load it again.
  return (
    <div class={fill ? "ext-frame-wrap fill" : "ext-frame-wrap"} hidden={hidden}>
      <iframe
        ref={frame}
        class={className ?? (fill ? "ext-frame fill" : "ext-frame")}
        src={extension.url}
        onLoad={() => handle.current?.loaded()}
        sandbox="allow-scripts"
        referrerpolicy="no-referrer"
        title={title}
        style={{ height: fill ? undefined : `${height}px`, visibility: revealed ? undefined : "hidden" }}
        tabIndex={context.mode === "background" ? -1 : undefined}
      />
      <p class="muted ext-loading" role="status" hidden={context.mode === "background" || revealed}>
        Chargement de l'extension {extension.name}…
      </p>
    </div>
  );
}

/** The hidden frames of the extensions that have tools, compaction, menus or actions. */
export function BackgroundFrames() {
  const c = useController();
  const background = c.extensions.filter(needsBackground);
  if (background.length === 0) return null;
  return (
    <div class="ext-background" hidden>
      {background.map((extension) => (
        <ExtensionFrame key={extension.url} extension={extension} context={{ mode: "background" }} title={`Extension ${extension.name} (arrière-plan)`} />
      ))}
    </div>
  );
}

const STATUS_LABEL: Record<Interaction["status"], string> = {
  pending: "En attente de votre réponse",
  answered: "Répondu",
  cancelled: "Annulé",
  shown: "Affiché",
};

function pretty(value: unknown): string {
  try {
    return JSON.stringify(value, null, 2);
  } catch {
    return String(value);
  }
}

/** A short line that says what a request asks, when its arguments say it plainly. */
function summary(request: unknown): string | null {
  if (!request || typeof request !== "object") return null;
  const r = request as Record<string, unknown>;
  for (const key of ["question", "title", "text", "description"]) if (typeof r[key] === "string" && r[key]) return r[key] as string;
  return null;
}

/** The kernel's own rendering of a request: what it asks, its state, an answer in JSON. */
function FallbackInteraction({ interaction, reason }: { interaction: Interaction; reason: string }) {
  const c = useController();
  const [text, setText] = useState("");
  const [local, setLocal] = useState("");
  const pending = interaction.status === "pending" && interaction.blocking;
  const busy = !!c.interactionBusy[interaction.id];
  const line = summary(interaction.request);
  const id = interaction.id.replace(/[^a-zA-Z0-9_-]/g, "-");

  const submit = async (event: Event) => {
    event.preventDefault();
    let response: unknown;
    try {
      response = JSON.parse(text);
    } catch {
      setLocal("Ce n'est pas du JSON valide.");
      return;
    }
    setLocal("");
    try {
      await c.answerInteraction(interaction.id, response);
    } catch {
      // The error of the server is shown next to the request.
    }
  };

  return (
    <div class="interaction-fallback">
      <p class="hint">{reason}</p>
      {line && <p class="interaction-summary">{line}</p>}
      <details>
        <summary>Données de la demande</summary>
        <pre class="tool-pre">{pretty(interaction.request)}</pre>
      </details>
      {interaction.status === "answered" && (
        <>
          <p class="tool-line muted">Réponse</p>
          <pre class="tool-pre" aria-label="Réponse enregistrée">
            {pretty(interaction.response)}
          </pre>
        </>
      )}
      {pending && (
        <form class="interaction-answer" onSubmit={submit}>
          {interaction.schema !== undefined && (
            <details>
              <summary>Format de réponse attendu</summary>
              <pre class="tool-pre">{pretty(interaction.schema)}</pre>
            </details>
          )}
          <label>
            Réponse (JSON)
            <textarea
              rows={3}
              value={text}
              spellcheck={false}
              aria-invalid={local ? "true" : undefined}
              aria-describedby={local ? `local-${id}` : undefined}
              onInput={(e) => setText((e.target as HTMLTextAreaElement).value)}
            />
          </label>
          {local && (
            <p class="field-error" id={`local-${id}`} role="alert">
              {local}
            </p>
          )}
          <button class="btn" type="submit" disabled={busy || !text.trim()}>
            Envoyer la réponse
          </button>
        </form>
      )}
    </div>
  );
}

/** A request in the conversation, in place of the result of its call (EXT-04, EXT-05). */
export function InteractionBlock({ interaction }: { interaction: Interaction }) {
  const c = useController();
  const extension = c.extension(interaction.extension);
  const usable = c.rendersInteractions(extension);
  const [timedOut, setTimedOut] = useState(false);
  const error = c.interactionErrors[interaction.id];
  const busy = !!c.interactionBusy[interaction.id];
  const pendingBlocking = interaction.status === "pending" && interaction.blocking;
  const name = extension?.name ?? interaction.extension;
  const headID = `interaction-${interaction.id.replace(/[^a-zA-Z0-9_-]/g, "-")}`;
  const tool = localTool(interaction);

  let reason = "";
  if (!extension) reason = `L'extension « ${interaction.extension} » n'est pas disponible pour vous.`;
  else if (!usable) reason = `L'extension « ${name} » n'a plus le droit d'afficher des demandes.`;
  else if (timedOut) reason = `L'extension « ${name} » ne répond pas.`;

  return (
    <section class={`interaction interaction-${interaction.status}`} aria-labelledby={headID} data-interaction={tool}>
      <header class="interaction-head" id={headID}>
        <span class="interaction-title">{interaction.status === "shown" ? name : "Question de l'agent"}</span>
        <span class="muted">{interaction.status === "shown" ? tool : name}</span>
        <span class={pendingBlocking ? "tag info" : "tag"}>{STATUS_LABEL[interaction.status]}</span>
      </header>
      {extension && usable && !timedOut ? (
        <ExtensionFrame
          extension={extension}
          context={{ mode: "interaction", interaction }}
          interaction={interaction}
          title={`${name} : ${tool}`}
          onTimeout={() => setTimedOut(true)}
        />
      ) : (
        <FallbackInteraction interaction={interaction} reason={reason} />
      )}
      {error && (
        <p class="notice danger interaction-error" role="alert">
          {error}
        </p>
      )}
      {pendingBlocking && (
        <div class="interaction-actions">
          <button class="btn" type="button" disabled={busy} onClick={() => void c.cancelInteraction(interaction.id).catch(() => {})}>
            Annuler la demande
          </button>
        </div>
      )}
    </section>
  );
}

/**
 * Content rendered by an extension, or by the kernel when the extension
 * does not answer in time.
 */
export function Rendered({ extension, context, title, children }: { extension: ExtensionInfo | undefined; context: FrameContext; title: string; children: ComponentChildren }) {
  const [failed, setFailed] = useState(false);
  if (!extension || failed) return <>{children}</>;
  return <ExtensionFrame extension={extension} context={context} title={title} onTimeout={() => setFailed(true)} />;
}

/** A panel of an extension, with who provides it and its priority (EXT-02). */
export function ExtensionPanel({ entry, fallback }: { entry: PanelRef; fallback?: ComponentChildren }) {
  const c = useController();
  const [failed, setFailed] = useState(false);
  const id = `ext-panel-${entry.extension.id}-${entry.panel.id}`;
  if (failed && fallback) return <>{fallback}</>;
  return (
    <section class="ext-panel" aria-labelledby={id}>
      <div class="side-head">
        <h2 id={id}>{entry.panel.title}</h2>
        <span class="hint">
          {entry.extension.name} · priorité {entry.extension.priority}
        </span>
      </div>
      {failed ? (
        <p class="notice">Ce panneau ne répond pas.</p>
      ) : (
        <ExtensionFrame
          extension={entry.extension}
          context={{ mode: "panel", panel: entry.panel }}
          fileVersion={[c.save.revision]}
          title={`${entry.panel.title} (${entry.extension.name})`}
          onTimeout={() => setFailed(true)}
        />
      )}
    </section>
  );
}

/** The actions the extensions add, above the composer. */
export function ExtensionActions() {
  const c = useController();
  const actions = entries(c.extensions, "actions");
  if (actions.length === 0) return null;
  return (
    <div class="ext-actions" role="group" aria-label="Actions des extensions">
      {actions.map((ref) => (
        <button
          key={`${ref.extension.id}/${ref.panel.id}`}
          type="button"
          class="btn"
          title={`Fourni par ${ref.extension.name}`}
          onClick={() => void c.runContribution(ref, "action")}
        >
          {ref.panel.title}
        </button>
      ))}
    </div>
  );
}

/**
 * The view of the extensions: the ones that run in this workspace, the
 * commands they add and their side panels.
 */
export function ExtensionsView({ side }: { side: PanelRef[] }) {
  const c = useController();
  const menus = entries(c.extensions, "menus");
  return (
    <section class="ext-view" aria-labelledby="ext-view-title">
      <div class="side-head">
        <h2 id="ext-view-title">Extensions</h2>
      </div>
      {c.extensions.length === 0 ? (
        <p class="muted empty">Aucune extension n'est active dans ce workspace.</p>
      ) : (
        <ul class="ext-list" aria-label="Extensions actives">
          {c.extensions.map((extension) => (
            <li key={extension.id}>
              <span>{extension.name}</span>
              <span class="muted mono">{extension.version}</span>
            </li>
          ))}
        </ul>
      )}
      {menus.length > 0 && (
        <div class="ext-commands" role="group" aria-label="Commandes des extensions">
          {menus.map((ref) => (
            <button key={`${ref.extension.id}/${ref.panel.id}`} type="button" class="btn" title={`Fourni par ${ref.extension.name}`} onClick={() => void c.runContribution(ref, "menu")}>
              {ref.panel.title}
            </button>
          ))}
        </div>
      )}
      {side.map((entry) => (
        <ExtensionPanel key={`${entry.extension.id}/${entry.panel.id}`} entry={entry} />
      ))}
    </section>
  );
}
