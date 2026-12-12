// The loop of a turn, driven by the browser (PLAN 2.2, 2.8): send the user's
// message, ask the server for a step, run the calls of the answer, post
// their results, and ask again until the turn is over. The server keeps the
// history; the browser only adds events to it.

import { HardnessInterrupted } from "../vendor/hardness/hardness.js";
import type { StepHandlers } from "./api";
import type { SaveState } from "./publisher";
import type { ToolOutcome } from "./tools";
import type { Message, ToolStatus, Turn } from "./types";

export interface TurnApi {
  startTurn(content: string, holder: string): Promise<{ turn: Turn; message: Message }>;
  step(turnID: string, handlers: StepHandlers, signal?: AbortSignal): Promise<{ turn: Turn | null }>;
  postToolResult(turnID: string, callID: string, content: string, status: Extract<ToolStatus, "ok" | "error">): Promise<{ message: Message; replayed: boolean }>;
  invokeTool(turnID: string, callID: string, signal?: AbortSignal): Promise<{ message: Message; replayed: boolean }>;
  stopTurn(turnID: string): Promise<{ turn: Turn }>;
}

export interface TurnPublisher {
  publish(fallback?: "agent" | "human"): Promise<boolean>;
  idle(): Promise<void>;
  readonly committed: number;
  readonly state: SaveState;
}

export interface TurnShell {
  interrupt(): Promise<boolean>;
}

export interface TurnView {
  /** A message of the conversation, new or replacing one with its id. */
  message(message: Message): void;
  /** Text of the answer being written, or null when there is none. */
  draft(text: string | null): void;
  turn(turn: Turn): void;
  /** The local call running in the shell, or null. */
  running(callID: string | null): void;
}

export interface StopOutcome {
  /** A script was running and was cut short. */
  interrupted: boolean;
  /** Batches were published during the turn and nothing is left unsaved. */
  alreadySaved: boolean;
}

export interface TurnDeps {
  api: TurnApi;
  shell: TurnShell;
  publisher: TurnPublisher;
  runLocal(name: string, argumentsJSON: string): Promise<ToolOutcome>;
  holder: string;
}

const isAbort = (err: unknown) => err instanceof DOMException && err.name === "AbortError";

export class TurnRunner {
  #deps: TurnDeps;
  #view: TurnView;
  #turn: Turn | null = null;
  #abort: AbortController | null = null;
  #stopped = false;
  #committedAtStart = 0;

  constructor(deps: TurnDeps, view: TurnView) {
    this.#deps = deps;
    this.#view = view;
  }

  get turn(): Turn | null {
    return this.#turn;
  }

  #setTurn(turn: Turn) {
    this.#turn = turn;
    this.#view.turn(turn);
  }

  /**
   * Runs a whole turn. Errors of the server are thrown as they come: the
   * caller tells the user. A stop ends it quietly.
   */
  async send(content: string): Promise<void> {
    const { api } = this.#deps;
    this.#stopped = false;
    this.#committedAtStart = this.#deps.publisher.committed;

    const started = await api.startTurn(content, this.#deps.holder);
    this.#view.message(started.message);
    this.#setTurn(started.turn);

    // Stopped while the turn was being opened.
    if (this.#stopped) {
      this.#setTurn((await api.stopTurn(started.turn.id)).turn);
      return;
    }

    try {
      await this.#loop(started.turn.id);
    } catch (err) {
      if (this.#stopped && (err instanceof HardnessInterrupted || isAbort(err))) return;
      if (this.#stopped) return;
      throw err;
    } finally {
      this.#abort = null;
      this.#view.draft(null);
      this.#view.running(null);
    }
  }

  async #loop(turnID: string) {
    const { api } = this.#deps;
    const messages: Message[] = [];

    while (!this.#stopped) {
      this.#abort = new AbortController();
      let draft = "";
      this.#view.draft("");
      const outcome = await api.step(
        turnID,
        {
          onDelta: (text) => {
            draft += text;
            this.#view.draft(draft);
          },
          onMessage: (message) => {
            messages.push(message);
            this.#view.message(message);
            if (message.role === "assistant") this.#view.draft(null);
          },
        },
        this.#abort.signal,
      );
      this.#view.draft(null);
      if (outcome.turn) this.#setTurn(outcome.turn);
      if (!outcome.turn || outcome.turn.status !== "running") return;

      await this.#runCalls(turnID, messages);
    }
  }

  /** Runs the calls of the last answer that have no result yet. */
  async #runCalls(turnID: string, messages: Message[]) {
    const { api, publisher } = this.#deps;
    const last = messages.map((m) => m.role).lastIndexOf("assistant");
    if (last < 0) return;
    const answered = new Set(messages.slice(last + 1).filter((m) => m.role === "tool").map((m) => m.tool_call_id));

    for (const call of messages[last].tool_calls ?? []) {
      if (this.#stopped) return;
      // A call the server refused already has its result.
      if (answered.has(call.id)) continue;

      if (call.side === "server") {
        this.#view.running(call.id);
        const { message } = await api.invokeTool(turnID, call.id, this.#abort?.signal);
        this.#view.running(null);
        messages.push(message);
        this.#view.message(message);
        continue;
      }

      this.#view.running(call.id);
      const outcome = await this.#deps.runLocal(call.name, call.arguments);
      this.#view.running(null);

      // The call completed: what it changed is published before its result
      // reaches the model, so the model never builds on unsaved files.
      const saved = await publisher.publish("agent");
      if (this.#stopped) return;

      let content = outcome.content;
      if (!saved && publisher.state.kind !== "saved") {
        const reason = "reason" in publisher.state && publisher.state.reason ? `: ${publisher.state.reason}` : "";
        content += `\n[note: the files changed by this call could not be saved${reason}]`;
      }

      const { message } = await api.postToolResult(turnID, call.id, content, outcome.status);
      messages.push(message);
      this.#view.message(message);
    }
  }

  /**
   * Stops the turn (AGT-03): the script in progress is interrupted and its
   * writes are dropped, the stream is cut, then the server closes the turn.
   */
  async stop(): Promise<StopOutcome> {
    const turn = this.#turn;
    this.#stopped = true;
    this.#abort?.abort();

    const interrupted = await this.#deps.shell.interrupt();
    // A batch of a call that completed before the stop goes through.
    await this.#deps.publisher.idle();

    if (turn && (turn.status === "running" || turn.status === "waiting_interaction")) {
      const { turn: stopped } = await this.#deps.api.stopTurn(turn.id);
      this.#setTurn(stopped);
    }

    const { publisher } = this.#deps;
    return {
      interrupted,
      alreadySaved: publisher.committed > this.#committedAtStart && publisher.state.kind === "saved",
    };
  }
}
