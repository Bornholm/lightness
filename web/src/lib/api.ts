// Client of the workspace API. Every request that writes carries the CSRF
// token; every error comes back as an ApiError holding the server's message.

import type { ChatCommand } from "./commands";
import { readSSE } from "./sse";
import type {
  ApiErrorBody,
  Batch,
  CompactionRequest,
  Interaction,
  Lease,
  Mark,
  Message,
  ObjectsState,
  ProducedFile,
  Session,
  ShareOptions,
  SyncResult,
  ToolStatus,
  Turn,
  Workspace,
} from "./types";

/** A rendering of a published page of the workspace. */
export interface RenderRequest {
  kind: "screenshot" | "pdf";
  path: string;
  width?: number;
  height?: number;
  full_page?: boolean;
  paper?: string;
  landscape?: boolean;
}

export class ApiError extends Error {
  /** HTTP status, 0 when the request did not reach the server. */
  readonly status: number;
  readonly code: string;
  readonly body: ApiErrorBody;
  /**
   * The server of lightness wrote the answer, an error of its own: a proxy
   * did not stand in for it.
   */
  readonly fromServer: boolean;

  constructor(status: number, body: ApiErrorBody, fromServer = false) {
    super(body.message);
    this.status = status;
    this.code = body.code;
    this.body = body;
    this.fromServer = fromServer;
  }

  /**
   * True when the server may not have seen the request, or failed in a way
   * the same request could get past: the caller may send it again as is.
   */
  get transient(): boolean {
    return this.status === 0 || this.status >= 500 || this.code === "storage_unavailable";
  }
}

const NETWORK: ApiErrorBody = {
  code: "network",
  message: "Le serveur ne répond pas. Vérifiez la connexion puis réessayez.",
};

export type FetchFn = (input: string, init?: RequestInit) => Promise<Response>;

/** What the model does before its answer is whole. */
export interface Activity {
  /** Its reasoning so far, "" when it shows none. */
  reasoning: string;
  /** The tool call it is writing, and the size of its arguments so far. */
  tool: string;
  toolChars: number;
  /** What is tried again, and when, while the provider or the server fails. */
  retry?: string;
}

/** A new attempt at a request that failed in a way that may pass. */
export interface RetryNotice {
  /** Counted from 1, out of `of`. */
  attempt: number;
  of: number;
  delayMs: number;
  /** Who failed: the provider of the model, or the server of lightness. */
  source: "provider" | "server";
  reason: string;
}

/** How many times the tab resends a request that may pass, and the first wait. */
export const RETRIES = 4;
export let retryBaseMs = 1000;
/** For the tests: the first wait before a resend. */
export function setRetryBaseMs(ms: number) {
  retryBaseMs = ms;
}

/** A status a proxy answers while the server restarts or takes too long. */
const TRANSIENT = new Set([502, 503, 504]);

// When the page was last shown again: a phone that sleeps cuts the network of
// the page, and the retries spent meanwhile say nothing of the server.
let shownAt = 0;
if (typeof document !== "undefined") {
  document.addEventListener("visibilitychange", () => {
    if (!document.hidden) shownAt = Date.now();
  });
}

/**
 * Waits for a hidden page to be shown. True when the page was hidden at some
 * point since the given time: its retries start over.
 */
async function wasHidden(since: number, signal?: AbortSignal): Promise<boolean> {
  if (typeof document === "undefined") return false;
  if (!document.hidden) return shownAt >= since;
  await new Promise<void>((resolve, reject) => {
    const done = (settle: () => void) => {
      document.removeEventListener("visibilitychange", onShown);
      signal?.removeEventListener("abort", onAbort);
      settle();
    };
    const onShown = () => {
      if (!document.hidden) done(resolve);
    };
    const onAbort = () => done(() => reject(signal!.reason));
    document.addEventListener("visibilitychange", onShown);
    signal?.addEventListener("abort", onAbort, { once: true });
  });
  return true;
}

function sleep(ms: number, signal?: AbortSignal): Promise<void> {
  return new Promise((resolve, reject) => {
    if (signal?.aborted) return reject(signal.reason);
    const timer = setTimeout(() => {
      signal?.removeEventListener("abort", onAbort);
      resolve();
    }, ms);
    const onAbort = () => {
      clearTimeout(timer);
      reject(signal!.reason);
    };
    signal?.addEventListener("abort", onAbort, { once: true });
  });
}

/** What the page has of a turn when it asks for a step. */
export interface StepKnown {
  /** The name of the page: a page another one replaced is refused. */
  holder: string;
  /** The number of the last answer of the turn it received, 0 for none. */
  after: number;
}

export interface StepHandlers {
  onDelta(content: string): void;
  /** Reasoning of the model, as it comes. */
  onReasoning?(text: string): void;
  /** Progress of a tool call being written. */
  onToolProgress?(tool: string, chars: number): void;
  onMessage(message: Message): void;
  /** A request the step shows in the conversation. */
  onInteraction?(interaction: Interaction): void;
  /** The provider or the server failed, and the request is tried again. */
  onRetry?(notice: RetryNotice): void;
}

/** What recording the result of a call returns. */
export interface CallOutcome {
  message: Message;
  replayed: boolean;
  /** Files a server tool produced, given once. */
  files?: ProducedFile[];
}

/** What answering or cancelling an interaction returns. */
export interface InteractionOutcome {
  interaction: Interaction;
  message: Message;
  turn: Turn;
  replayed: boolean;
}

/**
 * The path of an interaction. Its identifier holds slashes that the server
 * reads as such: each segment is encoded, the slashes are kept.
 */
export function interactionPath(id: string): string {
  return id.split("/").map(encodeURIComponent).join("/");
}

/** An address of the preview: base is "/preview/<token>/". */
export interface PreviewGrant {
  token: string;
  base: string;
  expires_at: string;
}

/** A collection of files the instance holds for the extensions. */
export interface Collection {
  key: string;
  name: string;
  description: string;
  /** What it holds, for the extensions that look for it. May be empty. */
  kind: string;
}

export interface CollectionEntry {
  path: string;
  size: number;
}

/** A file read from a collection: its text, its bytes in base64, or why not. */
export interface CollectionContent {
  path: string;
  text?: string;
  base64?: string;
  empty?: boolean;
  error?: "not_found" | "too_large" | "over_budget";
}

export interface StepOutcome {
  turn: Turn | null;
}

/** Reports the bytes of a body sent so far. */
export type UploadProgress = (sent: number, total: number) => void;

/** Sends a body with XMLHttpRequest, for its progress, and answers as fetch would. */
function upload(method: string, path: string, headers: Record<string, string>, body: Uint8Array, signal: AbortSignal | undefined, onProgress: UploadProgress): Promise<Response> {
  return new Promise((resolve, reject) => {
    if (signal?.aborted) {
      reject(new DOMException("aborted", "AbortError"));
      return;
    }
    const xhr = new XMLHttpRequest();
    xhr.open(method, path);
    for (const [name, value] of Object.entries(headers)) xhr.setRequestHeader(name, value);
    xhr.responseType = "blob";
    xhr.upload.onprogress = (event) => onProgress(event.loaded, event.lengthComputable ? event.total : body.byteLength);
    xhr.onload = () => {
      const empty = xhr.status === 204 || xhr.status === 205 || xhr.status === 304;
      resolve(new Response(empty ? null : (xhr.response as Blob), { status: xhr.status, headers: { "Content-Type": xhr.getResponseHeader("Content-Type") ?? "" } }));
    };
    xhr.onerror = () => reject(new TypeError("network error"));
    xhr.onabort = () => reject(new DOMException("aborted", "AbortError"));
    signal?.addEventListener("abort", () => xhr.abort(), { once: true });
    xhr.send(body as unknown as XMLHttpRequestBodyInit);
  });
}

export class Api {
  readonly workspace: string;
  #csrf: string;
  #fetch: FetchFn;
  /** True with the fetch of the browser: an upload may then report its progress. */
  #native: boolean;
  /** Called on a 401: the session is gone. */
  onUnauthenticated: () => void = () => {};

  constructor(workspace: string, csrf: string, fetchFn?: FetchFn) {
    this.workspace = workspace;
    this.#csrf = csrf;
    this.#fetch = fetchFn ?? ((input, init) => fetch(input, init));
    this.#native = !fetchFn;
  }

  get base(): string {
    return `/api/workspaces/${encodeURIComponent(this.workspace)}`;
  }

  /**
   * Sends a request. An idempotent one, retry set, is sent again when the
   * network fails or a proxy answers 502, 503 or 504, up to RETRIES times,
   * waiting twice as long each time: the server restarts at a deployment,
   * and a proxy may give up on a slow answer.
   */
  async #send(
    method: string,
    path: string,
    body?: BodyInit | object | null,
    signal?: AbortSignal,
    retry = method === "GET" || method === "HEAD",
    onRetry?: (notice: RetryNotice) => void,
    onProgress?: UploadProgress,
  ): Promise<Response> {
    let since = Date.now();
    for (let attempt = 1; ; attempt++) {
      try {
        return await this.#sendOnce(method, path, body, signal, onProgress);
      } catch (err) {
        // A 502 the server wrote itself is an answer, a provider that
        // failed for good: only a proxy standing in for it is resent.
        const transient = err instanceof ApiError && (err.status === 0 || (TRANSIENT.has(err.status) && !err.fromServer));
        if (!retry || !transient || signal?.aborted) throw err;
        if (attempt > RETRIES) {
          if (!(await wasHidden(since, signal))) throw err;
          since = Date.now();
          attempt = 1;
        }
        const delay = retryBaseMs * 2 ** (attempt - 1) * (0.8 + Math.random() * 0.4);
        onRetry?.({
          attempt,
          of: RETRIES,
          delayMs: delay,
          source: "server",
          reason: err.status === 0 ? "le serveur est injoignable" : `le serveur a répondu ${err.status}`,
        });
        await sleep(delay, signal);
      }
    }
  }

  async #sendOnce(method: string, path: string, body?: BodyInit | object | null, signal?: AbortSignal, onProgress?: UploadProgress): Promise<Response> {
    const headers: Record<string, string> = { Accept: "application/json" };
    let payload: BodyInit | undefined;
    if (method !== "GET" && method !== "HEAD") headers["X-CSRF-Token"] = this.#csrf;
    if (body instanceof Blob || body instanceof Uint8Array || body instanceof ArrayBuffer) {
      headers["Content-Type"] = "application/octet-stream";
      payload = body as BodyInit;
    } else if (body !== undefined && body !== null) {
      headers["Content-Type"] = "application/json";
      payload = JSON.stringify(body);
    }

    let response: Response;
    try {
      // fetch does not tell how much of a body went out: XMLHttpRequest does.
      response =
        onProgress && this.#native && typeof XMLHttpRequest !== "undefined" && body instanceof Uint8Array
          ? await upload(method, path, headers, body, signal, onProgress)
          : await this.#fetch(path, { method, headers, body: payload, credentials: "same-origin", signal });
    } catch (err) {
      if (signal?.aborted) throw err;
      throw new ApiError(0, NETWORK);
    }

    if (!response.ok) throw await this.#error(response);
    return response;
  }

  async #error(response: Response): Promise<ApiError> {
    let body: ApiErrorBody | undefined;
    try {
      const parsed = await response.json();
      if (parsed && typeof parsed.error === "object") body = parsed.error;
    } catch {
      // Not JSON: a proxy, or a crash.
    }
    if (response.status === 401) this.onUnauthenticated();
    return new ApiError(
      response.status,
      body ?? { code: response.status >= 500 ? "internal" : "http", message: `Le serveur a répondu ${response.status}.` },
      body !== undefined,
    );
  }

  async #json<T>(method: string, path: string, body?: object | null, signal?: AbortSignal, retry?: boolean): Promise<T> {
    const response = await this.#send(method, path, body, signal, retry);
    if (response.status === 204) return undefined as T;
    return (await response.json()) as T;
  }

  session(holder: string): Promise<Session> {
    return this.#json("GET", `${this.base}/session?holder=${encodeURIComponent(holder)}`);
  }

  lease(holder: string, takeover = false): Promise<Lease> {
    return this.#json("POST", `${this.base}/lease`, { holder, takeover });
  }

  /** A zip of a folder, as the last saved revision holds it. */
  async exportFolder(path: string): Promise<Uint8Array> {
    const response = await this.#send("GET", `${this.base}/export.zip?path=${encodeURIComponent(path)}`);
    return new Uint8Array(await response.arrayBuffer());
  }

  async putBlob(sha: string, bytes: Uint8Array, onProgress?: UploadProgress): Promise<void> {
    // The address is the digest of the content: sending it twice is harmless.
    await this.#send("PUT", `${this.base}/blobs/${sha}`, bytes, undefined, true, undefined, onProgress);
  }

  async getBlob(sha: string): Promise<Uint8Array> {
    const response = await this.#send("GET", `${this.base}/blobs/${sha}`);
    return new Uint8Array(await response.arrayBuffer());
  }

  /** What changed in the folder of the workspace on its location. */
  syncFolder(holder: string, leaseEpoch: number, confirmRemovals = false): Promise<SyncResult> {
    return this.#json("POST", `${this.base}/sync`, {
      holder,
      lease_epoch: leaseEpoch,
      confirm_removals: confirmRemovals,
    });
  }

  commit(batch: Batch): Promise<{ revision: number; replayed: boolean }> {
    // A batch sent twice is replayed, not applied twice.
    return this.#json("POST", `${this.base}/commits`, batch, undefined, true);
  }

  async saveAgentState(reads: Record<string, string>, cwd: string): Promise<void> {
    await this.#json("PUT", `${this.base}/agent-state`, { reads, cwd }, undefined, true);
  }

  /** Records a first step only the browser sees. */
  async onboardingStep(step: string): Promise<void> {
    await this.#json("POST", "/api/onboarding/steps", { step });
  }

  async patchWorkspace(patch: { name?: string; model_id?: string }): Promise<Workspace> {
    return (await this.#json<{ workspace: Workspace }>("PATCH", this.base, patch)).workspace;
  }

  shareOptions(): Promise<ShareOptions> {
    return this.#json("GET", `${this.base}/shares`);
  }

  /** Makes a public link. */
  share(request: { kind: "conversation"; title: string; days: number } | { kind: "file"; path: string; days: number }): Promise<{ url: string; expires_at: string }> {
    return this.#json("POST", `${this.base}/shares`, request);
  }

  /** The objects the agent may use here, and the models they leave. */
  objects(): Promise<ObjectsState> {
    return this.#json("GET", `${this.base}/objects`);
  }

  /** Gives an object to the agent, or takes it back. */
  chooseObject(id: string, used: boolean): Promise<ObjectsState> {
    return this.#json("PUT", `${this.base}/objects/${encodeURIComponent(id)}`, { used });
  }

  /** The commands of the conversation the server expands. */
  async commands(): Promise<ChatCommand[]> {
    return (await this.#json<{ commands: ChatCommand[] }>("GET", `${this.base}/commands`)).commands ?? [];
  }

  /** Runs a command of a plugin whose answer is for the user. */
  async runCommand(name: string, args: string): Promise<string> {
    return (await this.#json<{ notice: string }>("POST", `${this.base}/commands/${encodeURIComponent(name)}`, { args })).notice;
  }

  /** /reset: the agent forgets the conversation. */
  async reset(): Promise<Mark> {
    return (await this.#json<{ mark: Mark }>("POST", `${this.base}/reset`, {})).mark;
  }

  /** /compact: the model of the workspace summarizes the conversation. */
  async compact(): Promise<Mark> {
    return (await this.#json<{ mark: Mark }>("POST", `${this.base}/compact`, {})).mark;
  }

  startTurn(content: string, holder: string, command = false, rewind = 0): Promise<{ turn: Turn; message: Message }> {
    const body: Record<string, unknown> = { content, holder };
    if (command) body.command = true;
    if (rewind > 0) body.rewind = rewind;
    return this.#json("POST", `${this.base}/turns`, body);
  }

  /**
   * Runs one step of a turn. Deltas and messages are handed over as they
   * arrive; an error event throws an ApiError, an abort throws the abort.
   * A stream that breaks is asked again: the step goes on without the page,
   * and the server gives it from its start, or its answer once it ended.
   * known says what the page has, so that no answer is lost nor taken twice.
   */
  async step(turnID: string, handlers: StepHandlers, signal?: AbortSignal, known?: StepKnown): Promise<StepOutcome> {
    let since = Date.now();
    for (let attempt = 1; ; attempt++) {
      const result = await this.#stepOnce(turnID, handlers, signal, known);
      if (!(result instanceof ApiError)) return result;
      if (signal?.aborted) throw result;
      if (attempt > RETRIES) {
        if (!(await wasHidden(since, signal))) throw result;
        since = Date.now();
        attempt = 1;
      }
      const delay = retryBaseMs * 2 ** (attempt - 1) * (0.8 + Math.random() * 0.4);
      handlers.onRetry?.({ attempt, of: RETRIES, delayMs: delay, source: "server", reason: "la connexion a été coupée pendant la réponse" });
      await sleep(delay, signal);
    }
  }

  /** One attempt of step: the outcome, or the error of a cut the step may get past. */
  async #stepOnce(turnID: string, handlers: StepHandlers, signal?: AbortSignal, known?: StepKnown): Promise<StepOutcome | ApiError> {
    const response = await this.#send("POST", `${this.base}/turns/${turnID}/steps`, known ?? null, signal, true, handlers.onRetry);
    const cut = new ApiError(0, { code: "network", message: "Le flux de réponse a été coupé avant la fin." });
    if (!response.body) return cut;

    let outcome: StepOutcome | null = null;
    let failure: ApiError | null = null;

    try {
      await readSSE(response.body, ({ event, data }) => {
        let parsed: any;
        try {
          parsed = JSON.parse(data);
        } catch {
          return;
        }
        switch (event) {
          case "delta":
            if (typeof parsed?.content === "string") handlers.onDelta(parsed.content);
            if (typeof parsed?.reasoning === "string") handlers.onReasoning?.(parsed.reasoning);
            if (typeof parsed?.tool === "string") handlers.onToolProgress?.(parsed.tool, Number(parsed.tool_chars) || 0);
            if (parsed?.retry && typeof parsed.retry === "object") {
              handlers.onRetry?.({
                attempt: Number(parsed.retry.attempt) || 0,
                of: Number(parsed.retry.of) || 0,
                delayMs: Number(parsed.retry.delay_ms) || 0,
                source: "provider",
                reason: String(parsed.retry.reason ?? ""),
              });
            }
            break;
          case "message":
            handlers.onMessage(parsed as Message);
            break;
          case "interaction":
            handlers.onInteraction?.(parsed as Interaction);
            break;
          case "done":
            outcome = { turn: (parsed?.turn as Turn) ?? null };
            break;
          case "error":
            failure = new ApiError(200, parsed?.error ?? { code: "internal", message: "Erreur pendant le tour." }, true);
            break;
        }
      });
    } catch (err) {
      if (signal?.aborted) throw err;
      return cut;
    }

    if (failure) throw failure;
    return outcome ?? cut;
  }

  postToolResult(turnID: string, callID: string, content: string, status: Extract<ToolStatus, "ok" | "error">, images?: string[]): Promise<CallOutcome> {
    // A result sent twice is replayed, not recorded twice.
    const body = images?.length ? { tool_call_id: callID, content, status, images } : { tool_call_id: callID, content, status };
    return this.#json("POST", `${this.base}/turns/${turnID}/tool-results`, body, undefined, true);
  }

  /**
   * Runs a server tool. confirmed says a person agreed to an action that
   * needs it. The call is sent again after a cut: the server gives
   * the result it has, and runs again only a tool that changes nothing
   * outside. A confirmed action is not: the person decides.
   */
  invokeTool(turnID: string, callID: string, signal?: AbortSignal, confirmed = false): Promise<CallOutcome> {
    return this.#json("POST", `${this.base}/turns/${turnID}/tool-calls/${encodeURIComponent(callID)}/invoke`, confirmed ? { confirmed: true } : null, signal, !confirmed);
  }

  /** Records that the user refused a server action that needed a confirmation. */
  declineTool(turnID: string, callID: string): Promise<CallOutcome> {
    return this.#json("POST", `${this.base}/turns/${turnID}/tool-calls/${encodeURIComponent(callID)}/decline`, null);
  }

  answerInteraction(id: string, holder: string, response: unknown): Promise<InteractionOutcome> {
    return this.#json("POST", `${this.base}/interactions/${interactionPath(id)}/answer`, { holder, response });
  }

  cancelInteraction(id: string, holder: string): Promise<InteractionOutcome> {
    return this.#json("POST", `${this.base}/interactions/${interactionPath(id)}/cancel`, { holder });
  }

  compaction(turnID: string): Promise<CompactionRequest> {
    return this.#json("GET", `${this.base}/turns/${turnID}/compaction`);
  }

  async proposeCompaction(turnID: string, extension: string, upToSeq: number, summary: string): Promise<void> {
    await this.#json("POST", `${this.base}/turns/${turnID}/compaction`, { extension, up_to_seq: upToSeq, summary });
  }

  /**
   * Has the server take a screenshot of a published page, or print it to
   * PDF. Answers the bytes and their type.
   */
  async render(request: RenderRequest, signal?: AbortSignal): Promise<{ type: string; bytes: Uint8Array }> {
    // Not resent on its own: a rendering costs a page load in a browser.
    const response = await this.#send("POST", `${this.base}/render`, request, signal);
    return { type: response.headers.get("Content-Type") ?? "", bytes: new Uint8Array(await response.arrayBuffer()) };
  }

  /** Asks for an address where the server serves the published files of the workspace. */
  preview(): Promise<PreviewGrant> {
    return this.#json("POST", `${this.base}/preview`, null);
  }

  collections(): Promise<{ collections: Collection[] }> {
    return this.#json("GET", `${this.base}/collections`);
  }

  collectionFiles(key: string): Promise<{ files: CollectionEntry[]; truncated: boolean }> {
    return this.#json("GET", `${this.base}/collections/${encodeURIComponent(key)}/files`);
  }

  collectionRead(key: string, paths: string[]): Promise<{ files: CollectionContent[] }> {
    return this.#json("POST", `${this.base}/collections/${encodeURIComponent(key)}/read`, { paths });
  }

  stopTurn(turnID: string): Promise<{ turn: Turn }> {
    return this.#json("POST", `${this.base}/turns/${turnID}/stop`, null);
  }
}
