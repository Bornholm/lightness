import type { ComponentChildren } from "preact";
import { useEffect, useRef, useState } from "preact/hooks";
import type { OfferedFile, PendingConfirmation } from "../app/controller";
import { useController } from "../app/hooks";
import { rendererFor } from "../lib/extensions";
import { parseCommand, suggest, unescapeSlash } from "../lib/commands";
import { ObjectPick } from "./ObjectPick";
import { filterModels, modelDetail, modelText } from "../lib/models";
import type { CatalogEntry, Mark, Message, RemoteTool, ToolCall, ToolStatus, Turn } from "../lib/types";
import { ExtensionActions, InteractionBlock, Rendered } from "./Extensions";
import { Icon } from "./Icon";
import { Markdown } from "./Markdown";
import { useAutoGrow } from "./autogrow";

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

// The argument that says what a call does, shown on its folded line: the
// script of the shell, the path of a file, the name of a skill.
const HINT_KEYS = ["script", "path", "command", "query", "url", "name", "id", "output"];

/** callHint is the first line of that argument, or "" when there is none. */
export function callHint(call: ToolCall): string {
  const args = parseArgs(call.arguments);
  if (!args) return "";
  for (const key of HINT_KEYS) {
    const value = args[key];
    if (typeof value !== "string") continue;
    const line = value.split("\n").find((l) => l.trim()) ?? "";
    if (line.trim()) return line.trim();
  }
  return "";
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

// The tone of a call: the icon it shows, and whether its status is said in
// words too. ok and running are told by the icon alone; the words
// stay for a screen reader.
const TONE_ICON: Record<string, "check" | "close" | "spinner" | null> = { ok: "check", error: "close", running: "spinner" };

function callState(result: Message | undefined, turn: Turn | null, running: boolean, confirming: boolean): { status: string; tone: string } {
  if (result?.tool_status) return { status: STATUS_LABEL[result.tool_status] ?? result.tool_status, tone: result.tool_status };
  if (running) return { status: "en cours…", tone: "running" };
  if (turn?.status === "running" || turn?.status === "waiting_interaction") return { status: confirming ? "à confirmer" : "en attente", tone: "pending" };
  // The turn closed before the call got a result.
  return { status: "interrompu", tone: "interrupted" };
}

function ToolCallCard({ call, result, turn, running }: { call: ToolCall; result?: Message; turn: Turn | null; running: boolean }) {
  const c = useController();
  const { status, tone } = callState(result, turn, running, !!c.confirmations[call.id]);
  const icon = TONE_ICON[tone] ?? null;
  const hint = callHint(call);

  return (
    <Fold
      class={`tool tool-${tone}`}
      summary={
        <>
          {icon && (
            <span class={`tool-icon${icon === "spinner" ? " spin" : ""}`}>
              <Icon name={icon} />
            </span>
          )}
          <span class="tool-name">{call.name}</span>
          <span class="tool-hint">{hint}</span>
          {call.side === "server" && <span class="tag server">serveur</span>}
          {call.extension && <span class="tag ext">extension</span>}
          <span class={tone === "ok" || tone === "running" ? "tool-status sr-only" : "tool-status tag"}>{status}</span>
          <span class="tool-chevron">
            <Icon name="down" />
          </span>
        </>
      }
    >
      <div class="tool-body">
        <p class="tool-label">Arguments</p>
        <CallArguments call={call} />
        {result?.tool_status === "unknown" && (
          <p class="tool-line">L'action a pu avoir lieu ou non. Elle n'a pas été relancée.</p>
        )}
        {result && (
          <>
            <p class="tool-label">Résultat</p>
            <Rendered
              extension={rendererFor(c.extensions, { tool: call.name })}
              context={{ mode: "renderer", renderer: { kind: "tool", name: call.name, data: { call, result: { content: result.content, status: result.tool_status } } } }}
              title={`Rendu du résultat de ${call.name}`}
            >
              <pre class="tool-pre tool-result">{result.content}</pre>
            </Rendered>
          </>
        )}
      </div>
    </Fold>
  );
}

/** A call of the agent and the message that made it. */
interface CallEntry {
  call: ToolCall;
  message: Message;
}

/** Past this many calls in a row, the older ones fold into one line. */
const GROUP_FOLD_AFTER = 3;
/** The calls a folded group still shows, the latest. */
const GROUP_KEEP = 2;

/**
 * The calls the agent made one after the other, with no words between
 * them, in one list. The older ones of a long run fold into one line, unless
 * one of them has not ended.
 */
function CallGroup({ entries, results, turn, runningCall }: { entries: CallEntry[]; results: Map<string, Message>; turn: Turn | null; runningCall: string | null }) {
  const c = useController();
  const [unfolded, setUnfolded] = useState(false);
  const state = (e: CallEntry) => callState(results.get(`${e.message.turn_id}/${e.call.id}`), turn && turn.id === e.message.turn_id ? turn : null, runningCall === e.call.id, !!c.confirmations[e.call.id]);
  const older = entries.length > GROUP_FOLD_AFTER ? entries.slice(0, entries.length - GROUP_KEEP) : [];
  const ended = older.every((e) => ["ok", "error", "refused", "interrupted", "unknown"].includes(state(e).tone));
  const foldable = older.length > 0 && ended;
  const fold = foldable && !unfolded;
  const shown = fold ? entries.slice(entries.length - GROUP_KEEP) : entries;
  const failed = older.filter((e) => state(e).tone !== "ok").length;

  return (
    <div class="calls" role="group" aria-label={entries.length === 1 ? "Appel d'outil" : `${entries.length} appels d'outils`}>
      {/* The button stays once the group is unfolded: it keeps the focus,
          and folds the group again. */}
      {foldable && (
        <button type="button" class="calls-fold" aria-expanded={unfolded} onClick={() => setUnfolded(!unfolded)}>
          <span class={failed ? "tool-icon calls-fold-bad" : "tool-icon calls-fold-ok"}>
            <Icon name={failed ? "close" : "check"} />
          </span>
          <span class="calls-fold-label">
            {older.length} appels précédents{failed ? `, dont ${failed} sans succès` : ", réussis"}
          </span>
          <span class="tool-chevron">
            <Icon name="down" />
          </span>
        </button>
      )}
      {shown.map((e) => (
        <ToolCallCard
          key={`${e.message.turn_id}/${e.call.id}`}
          call={e.call}
          result={results.get(`${e.message.turn_id}/${e.call.id}`)}
          turn={turn && turn.id === e.message.turn_id ? turn : null}
          running={runningCall === e.call.id}
        />
      ))}
    </div>
  );
}

/** What the conversation shows, in order: calls in a row make one group. */
type Item =
  | { kind: "user"; message: Message }
  | { kind: "text"; message: Message }
  | { kind: "calls"; entries: CallEntry[] }
  | { kind: "interaction"; entry: CallEntry }
  | { kind: "call"; entry: CallEntry }
  | { kind: "mark"; mark: Mark };

/**
 * itemsOf lays the messages out. A call that waits on a confirmation or
 * offers a file stands alone, with what it brings under it; a request to
 * the user stands in place of its call.
 */
export function itemsOf(messages: Message[], marks: Mark[], alone: (entry: CallEntry) => "interaction" | "call" | null): Item[] {
  const after = new Map<number, Mark[]>();
  for (const mark of marks) after.set(mark.after_seq, [...(after.get(mark.after_seq) ?? []), mark]);
  const items: Item[] = [];
  let group: CallEntry[] | null = null;
  for (const m of messages) {
    if (m.role === "user") {
      items.push({ kind: "user", message: m });
      group = null;
    } else if (m.role === "assistant") {
      if (m.content) {
        items.push({ kind: "text", message: m });
        group = null;
      }
      for (const call of m.tool_calls ?? []) {
        const entry = { call, message: m };
        const kind = alone(entry);
        if (kind) {
          items.push(kind === "interaction" ? { kind: "interaction", entry } : { kind: "call", entry });
          group = null;
        } else if (group) {
          group.push(entry);
        } else {
          group = [entry];
          items.push({ kind: "calls", entries: group });
        }
      }
    }
    const marked = after.get(m.seq);
    if (marked) {
      for (const mark of marked) items.push({ kind: "mark", mark });
      group = null;
    }
  }
  return items;
}

function AssistantText({ message }: { message: Message }) {
  const c = useController();
  return (
    <article class="msg msg-assistant" aria-label="Réponse de l'agent">
      <Rendered
        extension={rendererFor(c.extensions, { role: "assistant" })}
        context={{ mode: "renderer", renderer: { kind: "message", name: "assistant", data: { content: message.content } } }}
        title="Rendu de la réponse de l'agent"
      >
        <Markdown source={message.content} />
      </Rendered>
    </article>
  );
}

/** A call that brings something with it: a confirmation, files offered. */
function LoneCall({ entry, results, turn, runningCall }: { entry: CallEntry; results: Map<string, Message>; turn: Turn | null; runningCall: string | null }) {
  const c = useController();
  const { call, message } = entry;
  const confirmation = c.confirmations[call.id];
  return (
    <div class="call">
      <CallGroup entries={[entry]} results={results} turn={turn} runningCall={runningCall} />
      {confirmation && <ConfirmCard pending={confirmation} />}
      {c.offered
        .filter((o) => o.turnID === message.turn_id && o.callID === call.id)
        .map((o) => (
          <OfferedFileCard key={o.key} offered={o} />
        ))}
    </div>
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
  const items = itemsOf(c.messages, c.marks, ({ call, message }) => {
    if (call.side === "interaction" && c.interactionFor(message.turn_id, call.id)) return "interaction";
    if (c.confirmations[call.id] || c.offered.some((o) => o.turnID === message.turn_id && o.callID === call.id)) return "call";
    return null;
  });

  return (
    <div class="messages" role="region" aria-label="Fil de la conversation" tabIndex={0}>
      <div role="log" aria-live="polite" aria-relevant="additions" aria-label="Conversation" class="messages-log">
        {items.map((item, i) => {
          switch (item.kind) {
            case "user":
              return <UserMessage key={item.message.id} message={item.message} />;
            case "text":
              return <AssistantText key={item.message.id} message={item.message} />;
            case "calls":
              return <CallGroup key={`${item.entries[0]!.message.turn_id}/${item.entries[0]!.call.id}`} entries={item.entries} results={results} turn={lastTurn} runningCall={c.runningCall} />;
            case "call":
              return <LoneCall key={`${item.entry.message.turn_id}/${item.entry.call.id}`} entry={item.entry} results={results} turn={lastTurn} runningCall={c.runningCall} />;
            case "interaction":
              return <InteractionBlock key={`${item.entry.message.turn_id}/${item.entry.call.id}`} interaction={c.interactionFor(item.entry.message.turn_id, item.entry.call.id)!} />;
            case "mark":
              return <ConversationMark key={`mark-${i}-${item.mark.at}`} mark={item.mark} />;
          }
        })}
      </div>
      {c.messages.length === 0 && c.draft === null && c.writer && c.starters.length > 0 && (
        <section class="starters" aria-labelledby="starters-title">
          <h2 id="starters-title">Pour commencer</h2>
          <ul>
            {c.starters.map((text) => (
              <li key={text}>
                <button type="button" onClick={() => c.suggestMessage(text)}>
                  {text}
                </button>
              </li>
            ))}
          </ul>
        </section>
      )}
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
            <p class="tool-progress">
              <span class="tool-icon spin">
                <Icon name="spinner" />
              </span>
              <span class="sr-only">Prépare </span>
              <span class="tool-name">{c.activity.tool}</span>
              <span class="tool-progress-size">{formatChars(c.activity.toolChars)}</span>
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

/**
 * The model of the workspace, picked under the message. The field filters
 * the models on their name, provider and identifier as one types; the
 * arrows move in the list, Enter picks, Escape leaves it as it was.
 */
function ModelPick() {
  const c = useController();
  const models = c.models;
  const selected = models.find((m) => m.id === c.workspace.model_id);
  const [open, showList] = useState(false);
  // Known before the next render: two keys may come in between.
  const opened = useRef(false);
  const setOpen = (on: boolean) => {
    opened.current = on;
    showList(on);
  };
  const [query, setQuery] = useState("");
  const [active, setActive] = useState(0);
  const list = useRef<HTMLUListElement>(null);
  const field = useRef<HTMLInputElement>(null);
  const shown = open ? filterModels(models, query) : [];
  const current = Math.min(active, shown.length - 1);

  useEffect(() => {
    if (open) list.current?.querySelector('[aria-selected="true"]')?.scrollIntoView({ block: "nearest" });
  }, [open, current]);

  // Closed while it keeps the focus, after Escape or a pick, the field selects
  // the name it shows: what one types or pastes then replaces it. The effect
  // may come after the first letter: it must not select that one.
  useEffect(() => {
    if (!open && !opened.current && field.current && document.activeElement === field.current) field.current.select();
  }, [open]);

  const start = () => {
    if (open) return;
    setQuery("");
    setActive(Math.max(selected ? models.indexOf(selected) : 0, 0));
    setOpen(true);
  };
  const close = () => {
    setOpen(false);
    setQuery("");
  };
  // The arrows drop that selection. Closed, whatever writes in the field or
  // erases from it starts a new filter: a key, a paste, a drop, a phone's
  // keyboard. typeahead.js does the same: change both.
  const startOver = (e: InputEvent) => {
    if (opened.current || !/^(insert|delete)/.test(e.inputType)) return;
    const input = e.target as HTMLInputElement;
    // A composition cannot be stopped: it replaces what is selected.
    if (!e.cancelable) return input.select();
    e.preventDefault();
    const typed = e.inputType.startsWith("insert") ? (e.data ?? e.dataTransfer?.getData("text/plain") ?? "") : "";
    input.value = typed;
    setQuery(typed);
    setActive(0);
    setOpen(true);
  };
  const pick = (m: CatalogEntry) => {
    close();
    if (m.id !== c.workspace.model_id) void c.selectModel(m.id);
  };

  const text = selected ? modelText(selected) : "";
  const prompt = c.workspace.model_id ? "Modèle indisponible, choisissez-en un" : "Choisir un modèle";

  return (
    <div class="model-pick" data-tour="model">
      <input
        id="model-select"
        ref={field}
        type="text"
        role="combobox"
        aria-label="Modèle"
        aria-expanded={open}
        aria-controls="model-list"
        aria-autocomplete="list"
        aria-activedescendant={open && current >= 0 ? `model-option-${current}` : undefined}
        aria-invalid={c.notice?.pickModel ? "true" : undefined}
        autocomplete="off"
        spellcheck={false}
        value={open ? query : text}
        placeholder={open ? text || "Filtrer les modèles" : prompt}
        title={text || undefined}
        onFocus={start}
        onClick={start}
        onBlur={close}
        onBeforeInput={startOver}
        onInput={(e) => {
          setQuery((e.target as HTMLInputElement).value);
          setActive(0);
          setOpen(true);
        }}
        onKeyDown={(e) => {
          if (e.key === "ArrowDown" || e.key === "ArrowUp") {
            e.preventDefault();
            if (!open) return start();
            if (shown.length === 0) return;
            const step = e.key === "ArrowDown" ? 1 : -1;
            setActive((current + step + shown.length) % shown.length);
          } else if (e.key === "Enter" && !e.isComposing) {
            // The field sits in the form of the message: Enter never sends it.
            e.preventDefault();
            if (open && shown[current]) pick(shown[current]);
            else start();
          } else if (e.key === "Escape" && open) {
            e.preventDefault();
            close();
          } else if (e.key === "Tab") {
            close();
          }
        }}
      />
      <ul id="model-list" role="listbox" aria-label="Modèles" class="model-list" ref={list} hidden={!open || shown.length === 0}>
        {shown.map((m, i) => (
          <li
            key={m.id}
            id={`model-option-${i}`}
            role="option"
            aria-selected={i === current}
            class={i === current ? "active" : ""}
            onMouseDown={(e) => {
              e.preventDefault();
              pick(m);
            }}
          >
            <span class="model-name">{m.label}</span>
            <span class="model-detail">{` · ${modelDetail(m)}`}</span>
            {m.id === c.workspace.model_id ? <Icon name="check" /> : null}
          </li>
        ))}
      </ul>
      <Icon name="down" />
      {open && shown.length === 0 ? (
        <p class="model-list model-empty" role="status">
          Aucun modèle ne correspond à « {query.trim()} ».
        </p>
      ) : null}
    </div>
  );
}

export function Composer() {
  const c = useController();
  const [text, setText] = useState("");
  const [active, setActive] = useState(0);
  const [dismissed, setDismissed] = useState("");
  const area = useRef<HTMLTextAreaElement>(null);
  useAutoGrow(area, text);
  // A suggested message waits in the field: the user reads it, then sends it.
  useEffect(() => {
    if (!c.prefill) return;
    setText(c.prefill.text);
    area.current?.focus();
  }, [c.prefill?.n]);
  const disabled = !c.writer || c.sending || c.waiting || c.commanding || c.choosing;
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
      <form class="composer" onSubmit={submit} id="composer" data-tour="message">
        <textarea
            aria-label="Message"
            ref={area}
            rows={1}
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
          <div class="composer-picks">
            <ObjectPick />
            <ModelPick />
          </div>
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
              <Icon name="arrowUp" size={18} />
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
        {later && <p class="muted">La conversation repart de ce message : ce qui suit est retiré. Les fichiers restent tels qu'ils sont.</p>}
        <div class="msg-edit-actions">
          <button type="button" class="btn quiet" onClick={() => setEditing(null)}>
            Annuler
          </button>
          <button type="submit" class="btn primary" disabled={!editing.trim() || !c.canSend}>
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
        <button type="button" class="msg-edit btn ghost icon" onClick={() => setEditing(typed)} aria-label="Modifier ce message et le renvoyer" title="Modifier et renvoyer">
          <Icon name="pencil" />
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
