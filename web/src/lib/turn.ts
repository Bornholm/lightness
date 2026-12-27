// The loop of a turn, driven by the browser (PLAN 2.2, 2.8): send the user's
// message, ask the server for a step, run the calls of the answer, post
// their results, and ask again until the turn is over. The server keeps the
// history; the browser only adds events to it.
//
// A turn may wait for the user (EXT-04): a step that shows a blocking
// request ends with the status waiting_interaction. The loop then runs the
// other calls of the same answer and stops. Answering or cancelling the
// request makes the turn run again, and resume() picks the loop up.

import { HardnessInterrupted } from "../vendor/hardness/hardness.js";
import { type Activity, ApiError, type CallOutcome, type RetryNotice, type StepHandlers, type StepKnown } from "./api";

/** The end of the reasoning kept for display. */
const MAX_REASONING_CHARS = 4000;
import type { SaveState } from "./publisher";
import type { ToolOutcome } from "./tools";
import type { Interaction, Message, ProducedFile, Tool, ToolCall, ToolStatus, Turn } from "./types";

/** How long a tool result waits for the upload of a file a person adds. */
export const PEOPLE_PATIENCE_MS = 5_000;

export interface TurnApi {
  startTurn(content: string, holder: string, command?: boolean, rewind?: number): Promise<{ turn: Turn; message: Message }>;
  step(turnID: string, handlers: StepHandlers, signal?: AbortSignal, known?: StepKnown): Promise<{ turn: Turn | null }>;
  postToolResult(turnID: string, callID: string, content: string, status: Extract<ToolStatus, "ok" | "error">, images?: string[]): Promise<CallOutcome>;
  invokeTool(turnID: string, callID: string, signal?: AbortSignal, confirmed?: boolean): Promise<CallOutcome>;
  declineTool(turnID: string, callID: string): Promise<CallOutcome>;
  stopTurn(turnID: string): Promise<{ turn: Turn }>;
}

export interface TurnPublisher {
  publish(fallback?: "agent" | "human"): Promise<boolean>;
  idle(): Promise<void>;
  /** A change of the agent or of an extension waits to be published. Absent, it is taken as true. */
  readonly agentPending?: boolean;
  /** Blobs of a batch are on their way, whatever their size. */
  readonly uploading?: boolean;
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
  /** What the model does before its answer is whole, or null. */
  activity?(activity: Activity | null): void;
  /** The conversation was cut before the message of this number. */
  rewound?(fromSeq: number): Promise<void> | void;
  turn(turn: Turn): void;
  /** The local call running in the shell, or null. */
  running(callID: string | null): void;
  /** A request a step showed in the conversation. */
  interaction?(interaction: Interaction): void;
  /** Files a server tool returned for a call. */
  files?(call: ToolCall, files: ProducedFile[]): void;
}

/** What the user decided about a server action that needs a confirmation. */
export type Confirmation = "allow" | "decline";

export interface ConfirmRequest {
  call: ToolCall;
  tool: Tool;
  /** The previous attempt lost its connection: its outcome is not known. */
  retry: boolean;
  signal: AbortSignal;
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
  /** Runs a local tool of a Web extension, in its frame. */
  runExtension?(call: ToolCall, signal: AbortSignal): Promise<ToolOutcome>;
  /** Called before each step: the compaction by an extension goes there. */
  beforeStep?(turnID: string): Promise<void>;
  /** The tool of the catalog a call names. */
  tool?(name: string): Tool | undefined;
  /**
   * Asks the user whether a server action that needs it may run (SRV-04).
   * Rejects with an AbortError when the turn is stopped meanwhile.
   */
  confirm?(request: ConfirmRequest): Promise<Confirmation>;
}

const isAbort = (err: unknown) => err instanceof DOMException && err.name === "AbortError";

export class TurnRunner {
  #deps: TurnDeps;
  #view: TurnView;
  #turn: Turn | null = null;
  #abort: AbortController | null = null;
  #stopped = false;
  #looping = false;
  #committedAtStart = 0;
  /** The number of the last answer of the turn this page has. */
  #after = 0;

  constructor(deps: TurnDeps, view: TurnView) {
    this.#deps = deps;
    this.#view = view;
  }

  get turn(): Turn | null {
    return this.#turn;
  }

  /** True while the loop drives the turn. */
  get looping(): boolean {
    return this.#looping;
  }

  #setTurn(turn: Turn) {
    this.#turn = turn;
    this.#view.turn(turn);
  }

  /**
   * Takes a turn the server reports: one found open when the tab starts,
   * or the state an answer to a request returned. A loop in progress reads
   * it when it has run the calls it holds.
   */
  adopt(turn: Turn | null) {
    if (!turn) return;
    this.#turn = turn;
  }

  /**
   * Runs a whole turn. Errors of the server are thrown as they come: the
   * caller tells the user. A stop ends it quietly.
   */
  /** Opens a turn. A command, "/name arguments", becomes its text on the server. */
  /**
   * Starts a turn with the user's message. rewind, when above 0, is the
   * user message it replaces: the server removed it and all that followed.
   */
  async send(content: string, command = false, rewind = 0): Promise<void> {
    const { api } = this.#deps;
    this.#stopped = false;
    this.#committedAtStart = this.#deps.publisher.committed;

    this.#after = 0;
    const started = await api.startTurn(content, this.#deps.holder, command, rewind);
    if (rewind > 0) {
      // The server cut the conversation and opened the turn: whatever the
      // tab fails to tidy, the turn is driven.
      try {
        await this.#view.rewound?.(rewind);
      } catch (err) {
        console.warn("rewind", err);
      }
    }
    this.#view.message(started.message);
    this.#setTurn(started.turn);

    // Stopped while the turn was being opened.
    if (this.#stopped) {
      this.#setTurn((await api.stopTurn(started.turn.id)).turn);
      return;
    }

    await this.#drive(started.turn.id);
  }

  /**
   * Drives again a turn that runs and that no loop drives: after the answer
   * to a request, in this tab or after a reload, or a step that went on
   * while the page was closed. messages are those the page has: an answer
   * whose calls have no result is asked again, to run them. Does nothing
   * when no turn runs.
   */
  async resume(messages: Message[] = []): Promise<void> {
    const turn = this.#turn;
    if (!turn || turn.status !== "running" || this.#looping) return;
    this.#stopped = false;
    this.#committedAtStart = this.#deps.publisher.committed;
    this.#after = lastAnswer(messages.filter((m) => m.turn_id === turn.id));
    await this.#drive(turn.id);
  }

  async #drive(turnID: string) {
    this.#looping = true;
    try {
      // The loop returns when the turn stops running. An answer that came
      // while it was finishing makes it run again: no gap is left where
      // nobody drives it.
      while (!this.#stopped) {
        await this.#loop(turnID);
        if (this.#turn?.status !== "running") break;
      }
    } catch (err) {
      if (this.#stopped && (err instanceof HardnessInterrupted || isAbort(err))) return;
      if (this.#stopped) return;
      throw err;
    } finally {
      this.#looping = false;
      this.#abort = null;
      this.#view.draft(null);
      this.#view.activity?.(null);
      this.#view.running(null);
    }
  }

  async #loop(turnID: string) {
    const { api } = this.#deps;
    const messages: Message[] = [];

    while (!this.#stopped) {
      if (this.#deps.beforeStep) {
        await this.#deps.beforeStep(turnID);
        if (this.#stopped) return;
      }
      this.#abort = new AbortController();
      let draft = "";
      const activity: Activity = { reasoning: "", tool: "", toolChars: 0 };
      this.#view.draft("");
      this.#view.activity?.(null);
      const outcome = await api.step(
        turnID,
        {
          onDelta: (text) => {
            draft += text;
            this.#view.draft(draft);
            if (activity.retry) {
              activity.retry = undefined;
              this.#view.activity?.({ ...activity });
            }
          },
          onReasoning: (text) => {
            activity.retry = undefined;
            // The end is what tells what the model does now.
            activity.reasoning = (activity.reasoning + text).slice(-MAX_REASONING_CHARS);
            this.#view.activity?.({ ...activity });
          },
          onToolProgress: (tool, chars) => {
            activity.retry = undefined;
            activity.tool = tool;
            activity.toolChars = chars;
            this.#view.activity?.({ ...activity });
          },
          onMessage: (message) => {
            // A step whose end was lost gives its messages again.
            const known = messages.findIndex((m) => m.id === message.id);
            if (known >= 0) messages[known] = message;
            else messages.push(message);
            this.#view.message(message);
            if (message.role === "assistant") this.#view.draft(null);
          },
          onInteraction: (interaction) => this.#view.interaction?.(interaction),
          onRetry: (notice) => {
            // What came of the failed attempt goes: the next one starts over.
            draft = "";
            this.#view.draft("");
            activity.reasoning = "";
            activity.tool = "";
            activity.toolChars = 0;
            activity.retry = retryText(notice);
            this.#view.activity?.({ ...activity });
          },
        },
        this.#abort.signal,
        { holder: this.#deps.holder, after: this.#after },
      );
      this.#after = Math.max(this.#after, ...messages.filter((m) => m.role === "assistant").map((m) => m.seq));
      this.#view.draft(null);
      this.#view.activity?.(null);
      if (outcome.turn) this.#setTurn(outcome.turn);
      const status = outcome.turn?.status;
      // A turn that waits for the user still takes the results of the
      // other calls of the same answer.
      if (status !== "running" && status !== "waiting_interaction") return;

      await this.#runCalls(turnID, messages);
      if (this.#turn?.status !== "running") return;
    }
  }

  /**
   * Waits for a publication, or, when only people's files wait, for
   * PEOPLE_PATIENCE_MS at most: "uploading" then, if a file is indeed on
   * its way. A publication slow for another reason, or a change of the
   * agent seen meanwhile, is waited for.
   */
  async #published(publication: Promise<boolean>): Promise<boolean | "uploading"> {
    const { publisher } = this.#deps;
    if (publisher.agentPending ?? true) return publication;
    let timer: ReturnType<typeof setTimeout> | undefined;
    const patience = new Promise<"patience">((resolve) => {
      timer = setTimeout(() => resolve("patience"), PEOPLE_PATIENCE_MS);
    });
    try {
      const first = await Promise.race([publication, patience]);
      if (first !== "patience") return first;
      const uploading = publisher.uploading ?? (publisher.state.kind === "saving" && !!publisher.state.upload);
      if (uploading && !(publisher.agentPending ?? true)) {
        // It goes on in the background; its failure shows in the save status.
        publication.catch(() => {});
        return "uploading";
      }
      return await publication;
    } finally {
      clearTimeout(timer);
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
      // A call the server refused already has its result, and a request
      // shown in the conversation is answered by the user.
      if (answered.has(call.id) || call.side === "interaction") continue;

      if (call.side === "server") {
        const message = await this.#runServer(turnID, call);
        if (!message) return;
        messages.push(message);
        this.#view.message(message);
        continue;
      }

      this.#view.running(call.id);
      let outcome: ToolOutcome;
      try {
        outcome =
          call.extension && this.#deps.runExtension
            ? await this.#deps.runExtension(call, this.#abort?.signal ?? new AbortController().signal)
            : await this.#deps.runLocal(call.name, call.arguments);
      } catch (err) {
        // A script the shell stopped on its own, past its timeout, is a
        // result for the model: only a stop of the turn ends the turn.
        if (this.#stopped || !(err instanceof HardnessInterrupted)) throw err;
        outcome = {
          content: `error: ${err.message}. The shell was restarted from the state before the call: nothing this call wrote was kept.`,
          status: "error",
        };
      } finally {
        this.#view.running(null);
      }

      // The call completed: what it changed is published before its result
      // reaches the model, so the model never builds on unsaved files. A
      // file a person adds is not waited for long: the call changed
      // nothing, and the upload may take minutes.
      const saved = await this.#published(publisher.publish("agent"));
      if (this.#stopped) return;

      let content = outcome.content;
      if (saved === "uploading") {
        const upload = publisher.state.kind === "saving" ? publisher.state.upload : undefined;
        content += `\n[note: a file the user added${upload ? ` (${upload.path})` : ""} is still uploading; the changes of this call, if any, are saved. Server tools see the user's file once it is saved.]`;
      } else if (!saved && publisher.state.kind !== "saved") {
        const reason = "reason" in publisher.state && publisher.state.reason ? `: ${publisher.state.reason}` : "";
        content += `\n[note: the files changed by this call could not be saved${reason}]`;
      }

      const { message } = await api.postToolResult(turnID, call.id, content, outcome.status, outcome.images);
      messages.push(message);
      this.#view.message(message);
    }
  }

  /**
   * Runs a server call. A tool that acts outside the instance runs only
   * once a person allowed it, and is never sent again on its own: after a
   * lost connection, the person is asked again, and the server answers
   * that the outcome is unknown rather than running it twice.
   */
  async #runServer(turnID: string, call: ToolCall): Promise<Message | null> {
    const { api } = this.#deps;
    const tool = this.#deps.tool?.(call.name);

    if (!tool?.confirm || !this.#deps.confirm) {
      this.#view.running(call.id);
      const outcome = await api.invokeTool(turnID, call.id, this.#abort?.signal);
      this.#view.running(null);
      if (outcome.files?.length) this.#view.files?.(call, outcome.files);
      return outcome.message;
    }

    let retry = false;
    for (;;) {
      const signal = this.#abort?.signal ?? new AbortController().signal;
      const decision = await this.#deps.confirm({ call, tool, retry, signal });
      if (this.#stopped) return null;

      if (decision === "decline") return (await api.declineTool(turnID, call.id)).message;

      this.#view.running(call.id);
      try {
        const outcome = await api.invokeTool(turnID, call.id, signal, true);
        if (outcome.files?.length) this.#view.files?.(call, outcome.files);
        return outcome.message;
      } catch (err) {
        // The request may have reached the tool: the person decides.
        if (err instanceof ApiError && err.status === 0 && !this.#stopped) {
          retry = true;
          continue;
        }
        throw err;
      } finally {
        this.#view.running(null);
      }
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
    // A batch of a call that completed before the stop goes through. A
    // file a person adds goes on uploading after the stop.
    await this.#published(this.#deps.publisher.idle().then(() => true));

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

/**
 * lastAnswer is the number of the last answer of a turn that needs nothing
 * more: an answer whose calls have no result yet does not count.
 */
export function lastAnswer(messages: Message[]): number {
  const answers = messages.filter((m) => m.role === "assistant");
  const last = answers.at(-1);
  if (!last) return 0;
  const answered = new Set(messages.filter((m) => m.role === "tool" && m.seq > last.seq).map((m) => m.tool_call_id));
  const waiting = (last.tool_calls ?? []).some((call) => !answered.has(call.id));
  return waiting ? (answers.at(-2)?.seq ?? 0) : last.seq;
}

/** retryText says what failed and when it is tried again. */
export function retryText(notice: RetryNotice): string {
  const seconds = Math.max(1, Math.round(notice.delayMs / 1000));
  const who = notice.source === "provider" ? "Le fournisseur du modèle ne répond pas" : "Le serveur ne répond pas";
  const why = notice.reason ? ` (${notice.reason})` : "";
  return `${who}${why} : nouvel essai ${notice.attempt} sur ${notice.of} dans ${seconds} s…`;
}
