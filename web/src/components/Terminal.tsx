import { useEffect, useRef, useState } from "preact/hooks";
import { useController } from "../app/hooks";
import { Icon } from "./Icon";

export function Terminal({ narrow = false }: { narrow?: boolean }) {
  const c = useController();
  const [command, setCommand] = useState("");
  const history = useRef<string[]>([]);
  const position = useRef(0);
  const output = useRef<HTMLDivElement>(null);
  const seconds = Math.round((c.sandbox.timeout_ms ?? 10_000) / 1000);

  useEffect(() => {
    const el = output.current;
    if (el) el.scrollTop = el.scrollHeight;
  }, [c.terminal.length]);

  const submit = async (event: Event) => {
    event.preventDefault();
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

  const onKeyDown = (event: KeyboardEvent) => {
    if (event.key === "ArrowUp") {
      if (recall(-1)) event.preventDefault();
    } else if (event.key === "ArrowDown") {
      if (recall(1)) event.preventDefault();
    } else if (event.key === "c" && event.ctrlKey && c.terminalBusy) {
      event.preventDefault();
      void c.interruptCommand();
    }
  };

  return (
    <section class="terminal" aria-labelledby="terminal-title">
      <div class="side-head">
        <h2 id="terminal-title">Terminal</h2>
        <span class="muted">même workspace, {seconds} s par script</span>
      </div>
      <div ref={output} class="term-out" role="log" aria-live="polite" aria-label="Sortie du terminal" tabIndex={0}>
        {c.terminal.length === 0 && <span class="term-status">Les commandes s'exécutent dans le shell du workspace, avec vos droits.</span>}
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
        <input
          id="term-input"
          type="text"
          value={command}
          spellcheck={false}
          autocomplete="off"
          autocapitalize="off"
          disabled={!c.writer}
          onInput={(e) => setCommand((e.target as HTMLInputElement).value)}
          onKeyDown={onKeyDown}
        />
        {narrow && (
          <>
            <button type="button" class="btn icon" aria-label="Commande précédente" title="Commande précédente" disabled={!c.writer} onClick={() => recall(-1)}>
              <Icon name="up" />
            </button>
            <button type="button" class="btn icon" aria-label="Commande suivante" title="Commande suivante" disabled={!c.writer} onClick={() => recall(1)}>
              <Icon name="down" />
            </button>
          </>
        )}
        {c.terminalBusy ? (
          <button type="button" class="btn danger small" onClick={() => void c.interruptCommand()}>
            Interrompre
          </button>
        ) : (
          <button type="submit" class="btn small" disabled={!c.writer || !command.trim()}>
            Exécuter
          </button>
        )}
      </form>
      {!c.writer && <p class="hint">Lecture seule : le terminal est désactivé dans cet onglet.</p>}
    </section>
  );
}
