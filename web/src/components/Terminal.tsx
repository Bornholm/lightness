import { useEffect, useRef, useState } from "preact/hooks";
import { useController } from "../app/hooks";
import { Icon } from "./Icon";
import { useAutoGrow } from "./autogrow";

export function Terminal({ narrow = false }: { narrow?: boolean }) {
  const c = useController();
  const [command, setCommand] = useState("");
  const history = useRef<string[]>([]);
  const position = useRef(0);
  const output = useRef<HTMLDivElement>(null);
  const field = useRef<HTMLTextAreaElement>(null);
  useAutoGrow(field, command);

  useEffect(() => {
    const el = output.current;
    if (el) el.scrollTop = el.scrollHeight;
  }, [c.terminal.length]);

  const submit = async (event?: Event) => {
    event?.preventDefault();
    const script = command;
    if (!script.trim() || c.terminalBusy) return;
    history.current.push(script);
    position.current = history.current.length;
    setCommand("");
    await c.runCommand(script);
  };

  /** Moves in the history of the commands: -1 is the one before. */
  const recall = (step: -1 | 1): boolean => {
    const list = history.current;
    const next = position.current + step;
    if (next < 0 || next > list.length) return false;
    position.current = next;
    setCommand(list[next] ?? "");
    return true;
  };

  // Enter runs the command, Shift+Enter starts a new line of it. The arrows
  // move in the history from the first and the last line of the field, and
  // between its lines elsewhere.
  const onKeyDown = (event: KeyboardEvent) => {
    const area = event.currentTarget as HTMLTextAreaElement;
    if (event.key === "Enter" && !event.shiftKey && !event.isComposing) {
      void submit(event);
    } else if (event.key === "ArrowUp") {
      if (!area.value.slice(0, area.selectionStart).includes("\n") && recall(-1)) event.preventDefault();
    } else if (event.key === "ArrowDown") {
      if (!area.value.slice(area.selectionEnd).includes("\n") && recall(1)) event.preventDefault();
    } else if (event.key === "c" && event.ctrlKey && c.terminalBusy) {
      event.preventDefault();
      void c.interruptCommand();
    }
  };

  return (
    <section class="terminal" aria-labelledby="terminal-title">
      <div class="side-head">
        <h2 id="terminal-title">Terminal</h2>
      </div>
      <div ref={output} class="term-out" role="log" aria-live="polite" aria-label="Sortie du terminal" tabIndex={0}>
        {c.terminal.map((line) => (
          <div key={line.id} class={`term-${line.kind}`}>
            {line.text}
          </div>
        ))}
      </div>
      <form class="term-form" onSubmit={submit}>
        <label for="term-input" class="term-prompt">
          <span class="sr-only">Commande, dans </span>
          {c.prompt()}
        </label>
        <textarea
          ref={field}
          id="term-input"
          rows={1}
          value={command}
          spellcheck={false}
          autocomplete="off"
          autocapitalize="off"
          disabled={!c.writer}
          onInput={(e) => setCommand((e.target as HTMLTextAreaElement).value)}
          onKeyDown={onKeyDown}
        />
        {narrow && (
          <>
            <button type="button" class="btn ghost icon" aria-label="Commande précédente" title="Commande précédente" disabled={!c.writer} onClick={() => recall(-1)}>
              <Icon name="up" />
            </button>
            <button type="button" class="btn ghost icon" aria-label="Commande suivante" title="Commande suivante" disabled={!c.writer} onClick={() => recall(1)}>
              <Icon name="down" />
            </button>
          </>
        )}
        {c.terminalBusy ? (
          <button type="button" class="btn stop icon" aria-label="Interrompre" title="Interrompre (Ctrl+C)" onClick={() => void c.interruptCommand()}>
            <Icon name="stop" />
          </button>
        ) : (
          <button type="submit" class="btn primary icon" aria-label="Exécuter" title="Exécuter" disabled={!c.writer || !command.trim()}>
            <Icon name="enter" />
          </button>
        )}
      </form>
      {!c.writer && <p class="hint">Lecture seule : le terminal est désactivé dans cet onglet.</p>}
    </section>
  );
}
