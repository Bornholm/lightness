import { useEffect, useRef, useState } from "preact/hooks";
import { useController } from "../app/hooks";
import type { Message, ToolCall, ToolStatus, Turn } from "../lib/types";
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

function ToolCallCard({ call, result, turn, running }: { call: ToolCall; result?: Message; turn: Turn | null; running: boolean }) {
  let status: string;
  let tone: string;
  if (result?.tool_status) {
    status = STATUS_LABEL[result.tool_status] ?? result.tool_status;
    tone = result.tool_status;
  } else if (running) {
    status = "en cours…";
    tone = "running";
  } else if (turn?.status === "running") {
    status = "en attente";
    tone = "running";
  } else {
    // The turn closed before the call got a result.
    status = "interrompu";
    tone = "interrupted";
  }

  return (
    <details class={`tool tool-${tone}`}>
      <summary>
        <span class={call.side === "server" ? "tag server" : "tag"}>{call.side === "server" ? "Serveur" : "Local"}</span>
        <span class="tool-name">{call.name}</span>
        <span class="tool-status">{status}</span>
      </summary>
      <div class="tool-body">
        <CallArguments call={call} />
        {result && (
          <>
            <p class="tool-line muted">Résultat</p>
            <pre class="tool-pre">{result.content}</pre>
          </>
        )}
      </div>
    </details>
  );
}

function AssistantMessage({ message, results, turn, runningCall }: { message: Message; results: Map<string, Message>; turn: Turn | null; runningCall: string | null }) {
  return (
    <article class="msg msg-assistant" aria-label="Réponse de l'agent">
      {message.content && <Markdown source={message.content} />}
      {(message.tool_calls ?? []).map((call) => (
        <ToolCallCard
          key={call.id}
          call={call}
          result={results.get(`${message.turn_id}/${call.id}`)}
          turn={turn && turn.id === message.turn_id ? turn : null}
          running={runningCall === call.id}
        />
      ))}
    </article>
  );
}

function TurnState({ turn }: { turn: Turn | null }) {
  if (!turn) return null;
  if (turn.status === "failed") return <p class="notice danger">{turn.error || "Ce tour a échoué."}</p>;
  if (turn.status === "interrupted") return <p class="notice">Ce tour a été interrompu.</p>;
  return null;
}

export function Messages() {
  const c = useController();
  const end = useRef<HTMLDivElement>(null);
  const results = new Map<string, Message>();
  for (const m of c.messages) if (m.role === "tool" && m.tool_call_id) results.set(`${m.turn_id}/${m.tool_call_id}`, m);

  useEffect(() => {
    end.current?.scrollIntoView({ block: "end" });
  }, [c.messages.length, c.draft]);

  const lastTurn = c.turn;

  return (
    <div class="messages">
      <div role="log" aria-live="polite" aria-relevant="additions" aria-label="Conversation" class="messages-log">
        {c.messages.length === 0 && (
          <p class="muted empty">
            Posez une question ou demandez une tâche. L'agent travaille sur les fichiers de ce workspace, dans le navigateur.
          </p>
        )}
        {c.messages.map((m) => {
          if (m.role === "user")
            return (
              <article key={m.id} class="msg msg-user" aria-label="Votre message">
                <p>{m.content}</p>
              </article>
            );
          if (m.role === "assistant") return <AssistantMessage key={m.id} message={m} results={results} turn={lastTurn} runningCall={c.runningCall} />;
          return null;
        })}
      </div>
      {c.draft !== null && (
        <div class="msg msg-assistant msg-draft" aria-busy="true" aria-label="Réponse en cours">
          {c.draft ? <Markdown source={c.draft} /> : <p class="muted">L'agent réfléchit…</p>}
        </div>
      )}
      {!c.sending && <TurnState turn={lastTurn} />}
      <div ref={end} />
    </div>
  );
}

export function Composer() {
  const c = useController();
  const [text, setText] = useState("");
  const area = useRef<HTMLTextAreaElement>(null);
  const disabled = !c.writer || c.sending;

  const submit = async (event?: Event) => {
    event?.preventDefault();
    const content = text.trim();
    if (!content || disabled) return;
    setText("");
    const accepted = await c.send(content);
    if (!accepted) setText(content);
    area.current?.focus();
  };

  let hint = "Entrée pour envoyer, Maj+Entrée pour aller à la ligne.";
  if (!c.writer) hint = "Lecture seule : reprenez l'écriture dans cet onglet pour envoyer un message.";
  else if (c.sending) hint = "L'agent travaille. Stop arrête le tour.";

  return (
    <form class="composer" onSubmit={submit} id="composer">
      <label class="composer-field">
        Message
        <textarea
          ref={area}
          rows={2}
          value={text}
          onInput={(e) => setText((e.target as HTMLTextAreaElement).value)}
          onKeyDown={(e) => {
            if (e.key === "Enter" && !e.shiftKey && !e.isComposing) void submit(e);
          }}
          aria-describedby="composer-hint"
          readOnly={!c.writer}
          placeholder="Demandez quelque chose à l'agent"
        />
        <span id="composer-hint" class="hint">
          {hint}
        </span>
      </label>
      <button class="btn primary" type="submit" disabled={disabled || !text.trim()}>
        Envoyer
      </button>
    </form>
  );
}

export function Disclosure() {
  const c = useController();
  const model = c.currentModel;
  return (
    <p class="disclosure">
      {model ? `Le contenu de la conversation part chez ${model.provider_name}.` : "Aucun modèle n'est choisi."} Les fichiers enregistrés vont dans
      l'emplacement de stockage du workspace. Un outil serveur ne reçoit que les données de son appel.
    </p>
  );
}
