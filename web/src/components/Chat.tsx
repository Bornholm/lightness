import { Fragment, type ComponentChildren } from "preact";
import { useEffect, useRef, useState } from "preact/hooks";
import type { OfferedFile, PendingConfirmation } from "../app/controller";
import { useController } from "../app/hooks";
import { rendererFor } from "../lib/extensions";
import { parseCommand, suggest, unescapeSlash } from "../lib/commands";
import type { Mark, Message, RemoteTool, ToolCall, ToolStatus, Turn } from "../lib/types";
import { ExtensionActions, InteractionBlock, Rendered } from "./Extensions";
import { Icon } from "./Icon";
import { Markdown } from "./Markdown";

const STATUS_LABEL: Record<ToolStatus, string> = {
  ok: "ok",
  error: "erreur",
  refused: "refusé",
  interrupted: "interrompu",
  unknown: "État de l'action externe inconnu",
};

function parseArgs(raw: string): Record<string, unknown> | null {
  try {
    const parsed = JSON.parse(raw || "{}");
    return parsed && typeof parsed === "object" ? parsed : null;
  } catch {
    return null;
  }
}

/** What a call asks for, in a line or a block a person reads quickly. */
function CallArguments({ call }: { call: ToolCall }) {
  const args = parseArgs(call.arguments);
  if (!args) return <pre class="tool-pre">{call.arguments}</pre>;
  if (call.name === "shell_exec" && typeof args.script === "string") return <pre class="tool-pre">{args.script}</pre>;
  if (call.name === "write_file" && typeof args.path === "string") {
    return (
      <>
        <p class="tool-line">
          Écrit <code>{args.path}</code>
        </p>
        {typeof args.content === "string" && <pre class="tool-pre">{args.content}</pre>}
      </>
    );
  }
  if ((call.name === "read_file" || call.name === "list_dir") && Object.keys(args).length <= 1) {
    return (
      <p class="tool-line">
        {call.name === "read_file" ? "Lit" : "Liste"} <code>{String(args.path ?? ".")}</code>
      </p>
    );
  }
  return <pre class="tool-pre">{JSON.stringify(args, null, 2)}</pre>;
}

const EFFECT_LABEL: Record<string, string> = {
  read: "Lit des données",
  transmit: "Transmet des données hors de l'instance",
  modify_external: "Modifie quelque chose hors de l'instance",
};

function formatBytes(n: number): string {
  if (n >= 1 << 20) return `${(n / (1 << 20)).toFixed(1).replace(".", ",")} Mio`;
  if (n >= 1 << 10) return `${(n / (1 << 10)).toFixed(1).replace(".", ",")} Kio`;
  return `${n} o`;
}

function sourceLabel(remote: RemoteTool): string {
  return remote.source === "mcp" ? ` du serveur MCP « ${remote.label || remote.plugin} »` : ` du plugin « ${remote.plugin} »`;
}

/** A server action that waits for the user's decision (SRV-04). */
function ConfirmCard({ pending }: { pending: PendingConfirmation }) {
  const c = useController();
  const { call, tool, retry } = pending;
  const remote = tool.remote;
  const id = `confirm-${call.id.replace(/[^a-zA-Z0-9_-]/g, "-")}`;
  return (
    <section class="confirm" aria-labelledby={id} data-confirm={call.name}>
      <h3 id={id}>Autoriser l'action « {call.name} » ?</h3>
      {retry && (
        <p class="notice warn" role="alert">
          La connexion a été coupée pendant la tentative précédente : on ne sait pas si l'action a eu lieu. Elle n'a pas été relancée. Si vous
          autorisez de nouveau, le serveur ne la relance pas et indique que son état est inconnu.
        </p>
      )}
      <p>
        Cet outil{remote ? sourceLabel(remote) : ""} agit à l'extérieur de l'instance. Il ne s'exécute qu'avec votre accord.
      </p>
      <dl class="confirm-facts">
        <dt>Effets déclarés</dt>
        <dd>{(remote?.effects ?? []).length ? (remote?.effects ?? []).map((e) => EFFECT_LABEL[e] ?? e).join(" ; ") : "aucun"}</dd>
        <dt>Destinations approuvées</dt>
        <dd>{(remote?.destinations ?? []).length ? (remote?.destinations ?? []).join(", ") : "aucune"}</dd>
      </dl>
      <p class="tool-line muted">Arguments</p>
      <CallArguments call={call} />
      <div class="row tight">
        <button type="button" class="btn primary" onClick={() => c.decide(call.id, "allow")}>
          Autoriser
        </button>
        <button type="button" class="btn quiet" onClick={() => c.decide(call.id, "decline")}>
          Refuser
        </button>
      </div>
    </section>
  );
}

/** A file a server tool returned: it lives in the tab until the user saves it (SRV-06). */
function OfferedFileCard({ offered }: { offered: OfferedFile }) {
  const c = useController();
  const [path, setPath] = useState(() => c.defaultPath(offered.file));
  const id = `offered-${offered.key.replace(/[^a-zA-Z0-9_-]/g, "-")}`;
  const size = Math.floor((offered.file.data.length * 3) / 4);

  const download = () => {
    const bytes = c.offeredBytes(offered.key);
    if (!bytes) return;
    const url = URL.createObjectURL(new Blob([bytes as BlobPart], { type: offered.file.media_type || "application/octet-stream" }));
    const link = document.createElement("a");
    link.href = url;
    link.download = offered.file.name.replace(/^.*[\\/]/, "") || "fichier";
    document.body.append(link);
    link.click();
    link.remove();
    setTimeout(() => URL.revokeObjectURL(url), 10_000);
  };

  return (
    <section class="offered" aria-labelledby={id} data-offered={offered.file.name}>
      <h3 id={id}>
        Fichier produit : <code>{offered.file.name}</code>
      </h3>
      <p class="hint">
        {offered.file.media_type}, {formatBytes(size)}.{" "}
        {offered.savedAt ? "" : "Ce fichier n'existe que dans cet onglet tant qu'il n'est pas enregistré dans le workspace."}
      </p>
      <form
        class="offered-form"
        onSubmit={(event) => {
          event.preventDefault();
          void c.saveOffered(offered.key, path.trim());
        }}
      >
        <label>
          Chemin dans le workspace
          <input
            type="text"
            value={path}
            spellcheck={false}
            autocomplete="off"
            aria-invalid={offered.error ? "true" : undefined}
            aria-describedby={offered.error ? `${id}-error` : undefined}
            onInput={(e) => setPath((e.target as HTMLInputElement).value)}
          />
        </label>
        <div class="row tight">
          <button type="submit" class="btn primary" disabled={offered.busy || !path.trim() || !c.writer}>
            Enregistrer dans le workspace
          </button>
          <button type="button" class="btn quiet" onClick={download}>
            Télécharger
          </button>
        </div>
      </form>
      {offered.error && (
        <p class="field-error" id={`${id}-error`} role="alert">
          {offered.error}
        </p>
      )}
      {offered.savedAt && (
        <p class="save-ok" role="status">
          Enregistré dans {offered.savedAt}.
        </p>
      )}
    </section>
  );
}

function ToolCallCard({ call, result, turn, running }: { call: ToolCall; result?: Message; turn: Turn | null; running: boolean }) {
  const c = useController();
  let status: string;
  let tone: string;
  if (result?.tool_status) {
    status = STATUS_LABEL[result.tool_status] ?? result.tool_status;
    tone = result.tool_status;
  } else if (running) {
    status = "en cours…";
    tone = "running";
  } else if (turn?.status === "running" || turn?.status === "waiting_interaction") {
    status = c.confirmations[call.id] ? "à confirmer" : "en attente";
    tone = "running";
  } else {
    // The turn closed before the call got a result.
    status = "interrompu";
    tone = "interrupted";
  }

  return (
    <Fold
      class={`tool tool-${tone}`}
      summary={
        <>
        <span class={call.side === "server" ? "tag server" : call.extension ? "tag ext" : "tag"}>
          {call.side === "server" ? "Serveur" : call.extension ? "Extension" : "Local"}
        </span>
        <span class="tool-name">{call.name}</span>
        <span class="tool-status">{status}</span>
        </>
      }
    >
      <div class="tool-body">
        <CallArguments call={call} />
        {result?.tool_status === "unknown" && (
          <p class="tool-line">L'action a pu avoir lieu ou non. Elle n'a pas été relancée.</p>
        )}
        {result && (
          <>
            <p class="tool-line muted">Résultat</p>
            <Rendered
              extension={rendererFor(c.extensions, { tool: call.name })}
              context={{ mode: "renderer", renderer: { kind: "tool", name: call.name, data: { call, result: { content: result.content, status: result.tool_status } } } }}
              title={`Rendu du résultat de ${call.name}`}
            >
              <pre class="tool-pre">{result.content}</pre>
            </Rendered>
          </>
        )}
      </div>
    </Fold>
  );
}

function AssistantMessage({ message, results, turn, runningCall }: { message: Message; results: Map<string, Message>; turn: Turn | null; runningCall: string | null }) {
  const c = useController();
  return (
    <article class="msg msg-assistant" aria-label="Réponse de l'agent">
      {message.content && (
        <Rendered
          extension={rendererFor(c.extensions, { role: "assistant" })}
          context={{ mode: "renderer", renderer: { kind: "message", name: "assistant", data: { content: message.content } } }}
          title="Rendu de la réponse de l'agent"
        >
          <Markdown source={message.content} />
        </Rendered>
      )}
      {(message.tool_calls ?? []).map((call) => {
        const interaction = call.side === "interaction" ? c.interactionFor(message.turn_id, call.id) : undefined;
        // A request is shown in place of the result of its call.
        if (interaction) return <InteractionBlock key={call.id} interaction={interaction} />;
        const confirmation = c.confirmations[call.id];
        return (
          <div key={call.id} class="call">
            <ToolCallCard
              call={call}
              result={results.get(`${message.turn_id}/${call.id}`)}
              turn={turn && turn.id === message.turn_id ? turn : null}
              running={runningCall === call.id}
            />
            {confirmation && <ConfirmCard pending={confirmation} />}
            {c.offered
              .filter((o) => o.turnID === message.turn_id && o.callID === call.id)
              .map((o) => (
                <OfferedFileCard key={o.key} offered={o} />
              ))}
          </div>
        );
      })}
    </article>
  );
}

function TurnState({ turn }: { turn: Turn | null }) {
  if (!turn) return null;
  if (turn.status === "failed") return <p class="notice danger">{turn.error || "Ce tour a échoué."}</p>;
  if (turn.status === "interrupted") return <p class="notice">Ce tour a été interrompu.</p>;
  if (turn.status === "waiting_interaction")
    return (
      <p class="notice" role="status">
        L'agent attend votre réponse à la demande ci-dessus. Vous pouvez aussi l'annuler, ou arrêter le tour.
      </p>
    );
  return null;
}

/** Where the user reset or compacted the conversation. */
function ConversationMark({ mark }: { mark: Mark }) {
  const at = new Date(mark.at);
  const when = Number.isNaN(at.getTime()) ? "" : ` · ${at.toLocaleString("fr-FR", { dateStyle: "short", timeStyle: "short" })}`;
  return (
    <p class="conv-mark" role="note">
      {mark.kind === "reset" ? "/reset : l'agent ne voit plus ce qui précède" : "/compact : l'agent voit un résumé de ce qui précède"}
      <span class="muted">{when}</span>
    </p>
  );
}

export function Messages() {
  const c = useController();
  const end = useRef<HTMLDivElement>(null);
  const results = new Map<string, Message>();
  for (const m of c.messages) if (m.role === "tool" && m.tool_call_id) results.set(`${m.turn_id}/${m.tool_call_id}`, m);

  useEffect(() => {
    end.current?.scrollIntoView({ block: "end" });
  }, [c.messages.length, c.draft, c.activity?.tool, c.interactions.length, Object.keys(c.confirmations).length, c.offered.length, c.marks.length]);

  const lastTurn = c.turn;
  const marksAfter = new Map<number, Mark[]>();
  for (const mark of c.marks) marksAfter.set(mark.after_seq, [...(marksAfter.get(mark.after_seq) ?? []), mark]);

  return (
    <div class="messages" role="region" aria-label="Fil de la conversation" tabIndex={0}>
      <div role="log" aria-live="polite" aria-relevant="additions" aria-label="Conversation" class="messages-log">
        {c.messages.map((m) => {
          const after = marksAfter.get(m.seq) ?? [];
          let item = null;
          if (m.role === "user")
            item = <UserMessage key={m.id} message={m} />;
          else if (m.role === "assistant") item = <AssistantMessage key={m.id} message={m} results={results} turn={lastTurn} runningCall={c.runningCall} />;
          if (after.length === 0) return item;
          return (
            <Fragment key={m.id}>
              {item}
              {after.map((mark, i) => (
                <ConversationMark key={`${mark.at}-${i}`} mark={mark} />
              ))}
            </Fragment>
          );
        })}
      </div>
      {c.draft !== null && (
        <div class="msg msg-assistant msg-draft" aria-busy="true" aria-label="Réponse en cours">
          {c.activity?.reasoning ? (
            <details class="reasoning">
              <summary>{c.draft || c.activity.tool ? "Raisonnement" : "L'agent réfléchit…"}</summary>
              <p>{c.activity.reasoning}</p>
            </details>
          ) : null}
          {c.draft ? <Markdown source={c.draft} /> : null}
          {c.activity?.tool ? (
            <p class="muted tool-progress">
              Prépare <code>{c.activity.tool}</code> ({formatChars(c.activity.toolChars)})…
            </p>
          ) : null}
          {c.activity?.retry ? (
            <p class="muted tool-progress" role="status">
              {c.activity.retry}
            </p>
          ) : null}
          {!c.draft && !c.activity?.tool && !c.activity?.reasoning && !c.activity?.retry ? <p class="muted">L'agent réfléchit…</p> : null}
        </div>
      )}
      {!c.sending && <TurnState turn={lastTurn} />}
      <div ref={end} />
    </div>
  );
}

/** The model of the workspace, picked under the message. */
function ModelPick() {
  const c = useController();
  const models = c.models;
  const selected = c.workspace.model_id;
  const known = models.some((m) => m.id === selected);
  return (
    <label class="model-pick">
      <span class="sr-only">Modèle</span>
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
  );
}

export function Composer() {
  const c = useController();
  const [text, setText] = useState("");
  const [active, setActive] = useState(0);
  const [dismissed, setDismissed] = useState("");
  const area = useRef<HTMLTextAreaElement>(null);
  const disabled = !c.writer || c.sending || c.waiting || c.commanding;
  const command = parseCommand(text);
  const suggestions = dismissed === text ? [] : suggest(c.commands, text);
  const open = suggestions.length > 0 && !(suggestions.length === 1 && text === "/" + suggestions[0]!.name);
  const current = open ? Math.min(active, suggestions.length - 1) : -1;

  const complete = (name: string) => {
    setText(`/${name} `);
    setActive(0);
    area.current?.focus();
  };

  const submit = async (event?: Event) => {
    event?.preventDefault();
    const content = text.trim();
    if (!content) return;
    // /help runs in a tab that reads only; the other commands, like a
    // message, wait for the tab that writes.
    if (command && command.name !== "help" && disabled) return;
    if (!command && disabled) return;
    if (command) {
      if (await c.runChatCommand(command)) setText("");
      area.current?.focus();
      return;
    }
    setText("");
    const accepted = await c.send(unescapeSlash(content));
    if (!accepted) setText(content);
    // Back to the composer, unless the user moved on meanwhile: a turn can
    // end long after it was sent, and focus must not leave what they type in.
    const active = document.activeElement;
    if (!active || active === document.body) area.current?.focus();
  };

  let hint = "";
  if (!c.writer) hint = "Lecture seule : reprenez l'écriture dans cet onglet pour envoyer un message.";
  else if (c.sending) hint = "L'agent travaille. Le bouton carré, à la place d'Envoyer, arrête le tour.";
  else if (c.waiting) hint = "L'agent attend votre réponse à une demande de la conversation.";

  return (
    <div class="composer-zone">
      <ExtensionActions />
      <form class="composer" onSubmit={submit} id="composer">
        <label class="composer-field">
          <span class="sr-only">Message</span>
          <textarea
            ref={area}
            rows={2}
            value={text}
            aria-autocomplete="list"
            aria-controls="command-list"
            aria-activedescendant={open ? `command-${suggestions[current]!.name}` : undefined}
            onInput={(e) => {
              const value = (e.target as HTMLTextAreaElement).value;
              setText(value);
              setActive(0);
              // The list of the server may have changed since the page opened.
              if (value === "/") c.refreshCommands();
            }}
            onKeyDown={(e) => {
              if (open) {
                if (e.key === "ArrowDown" || e.key === "ArrowUp") {
                  e.preventDefault();
                  const step = e.key === "ArrowDown" ? 1 : -1;
                  setActive((current + step + suggestions.length) % suggestions.length);
                  return;
                }
                if (e.key === "Tab" || (e.key === "Enter" && !e.shiftKey && !e.isComposing)) {
                  e.preventDefault();
                  complete(suggestions[current]!.name);
                  return;
                }
                if (e.key === "Escape") {
                  e.preventDefault();
                  setDismissed(text);
                  return;
                }
              }
              if (e.key === "Enter" && !e.shiftKey && !e.isComposing) void submit(e);
            }}
            aria-describedby={hint ? "composer-hint" : undefined}
            readOnly={!c.writer}
            placeholder="Demandez quelque chose à l'agent"
          />
        </label>
        <ul id="command-list" role="listbox" aria-label="Commandes" class="command-list" hidden={!open}>
          {open &&
            suggestions.map((s, i) => (
              <li
                key={s.name}
                id={`command-${s.name}`}
                role="option"
                aria-selected={i === current}
                class={i === current ? "active" : ""}
                onMouseDown={(e) => {
                  e.preventDefault();
                  complete(s.name);
                }}
              >
                <span class="command-name">
                  /{s.name}
                  {s.hint ? <span class="muted"> {s.hint}</span> : null}
                </span>
                <span class="command-description">{s.description}</span>
              </li>
            ))}
        </ul>
        {hint && (
          <span id="composer-hint" class="hint">
            {hint}
          </span>
        )}
        <div class="composer-foot">
          <ModelPick />
          {c.stopping ? (
            <button class="btn stop icon" type="button" disabled aria-label="Arrêt en cours" title="Arrêt en cours">
              <span class="spin">
                <Icon name="spinner" />
              </span>
            </button>
          ) : c.canStop ? (
            <button
              class="btn stop icon"
              type="button"
              onClick={() => void c.stop()}
              aria-label="Arrêter le tour"
              title="Arrêter le tour et le script en cours"
              aria-describedby="stop-hint"
            >
              <Icon name="stop" />
            </button>
          ) : (
            <button class="btn primary icon" type="submit" disabled={(disabled && command?.name !== "help") || !text.trim()} aria-label="Envoyer" title="Envoyer">
              <Icon name="send" />
            </button>
          )}
          <span id="stop-hint" class="sr-only">
            Arrête le tour en cours et le script qui tourne. Ce qu'un script interrompu a écrit n'est pas enregistré.
          </span>
        </div>
      </form>
    </div>
  );
}

/** A size of text, for the progress of a call being written. */
function formatChars(n: number): string {
  if (n < 1000) return `${n} caractères`;
  return `${(n / 1000).toLocaleString("fr-FR", { maximumFractionDigits: 1 })} k caractères`;
}

/**
 * A message of the user. It can be edited and sent again: the conversation
 * then restarts from it, and what followed is removed.
 */
function UserMessage({ message: m }: { message: Message }) {
  const c = useController();
  const [editing, setEditing] = useState<string | null>(null);
  const area = useRef<HTMLTextAreaElement>(null);

  useEffect(() => {
    if (editing !== null) area.current?.focus();
  }, [editing !== null]);

  if (editing !== null) {
    const submit = async (event?: Event) => {
      event?.preventDefault();
      if (!editing.trim()) return;
      if (await c.resend(m.seq, editing)) setEditing(null);
    };
    const later = c.messages.some((other) => other.seq > m.seq);
    return (
      <form class="msg msg-user msg-editing" aria-label="Modifier votre message" onSubmit={submit}>
        <textarea
          ref={area}
          rows={Math.min(12, Math.max(2, editing.split("\n").length))}
          value={editing}
          aria-label="Nouveau texte du message"
          onInput={(e) => setEditing((e.target as HTMLTextAreaElement).value)}
          onKeyDown={(e) => {
            if (e.key === "Escape") setEditing(null);
            if (e.key === "Enter" && !e.shiftKey && !e.isComposing) void submit(e);
          }}
        />
        {later && <p class="muted small">La conversation repart de ce message : ce qui suit est retiré. Les fichiers restent tels qu'ils sont.</p>}
        <div class="msg-edit-actions">
          <button type="button" class="btn quiet small" onClick={() => setEditing(null)}>
            Annuler
          </button>
          <button type="submit" class="btn primary small" disabled={!editing.trim() || !c.canSend}>
            Renvoyer
          </button>
        </div>
      </form>
    );
  }

  // A text that starts with "/" was typed with "//": it is shown as typed.
  const typed = m.command || (m.content.startsWith("/") ? "/" + m.content : m.content);
  return (
    <article class="msg msg-user" aria-label="Votre message">
      {m.command ? (
        <>
          <p class="msg-command">{m.command}</p>
          <Fold class="msg-expanded" summary="Texte envoyé à l'agent">
            <p>{m.content}</p>
          </Fold>
        </>
      ) : (
        <p>{m.content}</p>
      )}
      {c.canSend && (
        <button type="button" class="msg-edit btn quiet small" onClick={() => setEditing(typed)} aria-label="Modifier ce message et le renvoyer" title="Modifier et renvoyer">
          Modifier
        </button>
      )}
    </article>
  );
}

/**
 * A block that unfolds. Its content exists only while it is open: Chromium
 * painted the content of closed blocks, a scrolling one above all, over
 * the blocks that follow in a long conversation.
 */
function Fold({ class: className, summary, children }: { class: string; summary: ComponentChildren; children: ComponentChildren }) {
  const [open, setOpen] = useState(false);
  return (
    <details class={className} open={open} onToggle={(e) => setOpen((e.currentTarget as HTMLDetailsElement).open)}>
      <summary>{summary}</summary>
      {open && children}
    </details>
  );
}
