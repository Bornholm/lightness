// The host of the Web extensions (PLAN 2.10, EXT-02, EXT-03).
//
// Each extension runs in frames sandboxed with "allow-scripts" only: an
// opaque origin, no cookie, no network (the server's CSP), no access to this
// document. The application and a frame talk by postMessage, through the
// protocol below; the host checks where every message comes from and
// refuses any call whose capability the administrator did not approve.
//
// Frames. One hidden "background" frame per extension that needs one (local
// tools, compaction, menus, actions), and one frame per thing shown: each
// interaction in the conversation, each panel, each custom rendering. A
// shown frame only ever holds what it shows, and a frame that fails takes
// only its own block with it: the kernel renders that block itself.
//
// Protocol, version 1. Every message is an object { lightness: 1, type, ... }.
//
//   frame -> host                       host -> frame
//   hello   { sdk }                     welcome  { context }
//   request { id, method, params }      response { id, ok, result | error }
//   result  { id, ok, result | error }  call     { id, method, params }
//   ready   {}                          event    { name, data }
//   resize  { height }
//
// Requests of a frame (method, capability needed):
//   files.read { path }               files.read
//   files.list { path }               files.read
//   files.write { path, content }     files.write
//   files.readBytes { path }          files.read; the content in base64, 16 MiB at most
//   files.writeBytes { path, data }   files.write; data in base64, 16 MiB at most
//   files.preview { path }            preview; an address of the preview of the published files
//   render.screenshot { path, output, width?, height?, full_page? }
//                                     render; a PNG of a published page, written at output
//   render.pdf { path, output, paper?, landscape? }
//                                     render; a PDF of a published page, written at output
//   conversation.read {}              conversation.read
//   collections.list {}               collections.read; the collections the person may read
//   collections.files { key }         collections.read; the files of one
//   collections.read { key, paths }   collections.read; 256 files at most, as text or base64
//   interaction.answer { response }   interactions, in the frame of that pending request
//   interaction.cancel {}             interactions, idem
// Calls of the host (method, capability needed):
//   tool { name, arguments }          tools
//   compaction { request }            compaction
//   action { id } / menu { id }       actions / menus
//   command { name, args }            commands; answers { notice?, prompt? }
// Events of the host: "interaction" (the request changed), "error" (the
// server refused an answer), "theme" (the interface went light or dark),
// "file" { path } (the file a viewer shows changed, or a revision was
// published), "files" (a revision was published, for the panels of an
// extension that reads the files). The context of the welcome carries the
// theme of that moment.
//
// A viewer frame shows a file of the editor and fills its area: the host
// ignores the heights it asks for.

import { ApiError, type Collection, type CollectionContent, type CollectionEntry, type RenderRequest } from "./api";
import type { ChatCommand } from "./commands";
import { decodeBase64, encodeBase64 } from "./files";
import { currentTheme, type Theme } from "./theme";
import type { CompactionRequest, ExtensionInfo, ExtensionSlot, ExtensionViewer, Interaction } from "./types";

export const PROTOCOL = 1;
export const SDK_VERSION = "1";

/** How long a frame has to answer a call of the host. */
export const CALL_TIMEOUT_MS = 30_000;
/**
 * How long a call of the host may last while its frame waits for a
 * rendering: a rendering waits for a slot and loads the page in a browser,
 * a minute by default on the server. The usual timeout applies otherwise.
 */
export const RENDER_CALL_TIMEOUT_MS = 180_000;
/**
 * How long a shown frame has to say it rendered once its page loaded,
 * before the kernel renders the block.
 */
export const READY_TIMEOUT_MS = 5_000;
/**
 * How long a shown frame may take to load its page: on a phone, the page of
 * a frame waits behind what else downloads, such as a module of the shell.
 */
export const LOAD_TIMEOUT_MS = 60_000;
/** How long the extension has to write a summary. */
export const COMPACTION_TIMEOUT_MS = 20_000;
/** Bounds of the height a frame may ask for. */
export const MIN_FRAME_HEIGHT = 32;
export const MAX_FRAME_HEIGHT = 1200;
/** Largest file content a frame may read or write through the host. */
const MAX_FILE_CHARS = 4 << 20;
/** Largest file a frame may read as bytes. */
export const MAX_FILE_BYTES = 16 << 20;

export type FrameMode = "background" | "interaction" | "panel" | "renderer" | "viewer";

/** The file a viewer frame shows, and the viewer of the manifest that shows it. */
export interface ViewerContext {
  id: string;
  title: string;
  path: string;
}

export interface FrameContext {
  mode: FrameMode;
  interaction?: Interaction;
  panel?: ExtensionSlot;
  /** What a renderer frame shows: a tool call and its result, or a message. */
  renderer?: { kind: "tool" | "message"; name: string; data: unknown };
  viewer?: ViewerContext;
}

/** Frames that fill their area: the heights they ask for are ignored. */
const sized = (mode: FrameMode) => mode !== "background" && mode !== "viewer";

/** What the host needs of the window of a frame. */
export interface FrameWindow {
  postMessage(message: unknown, targetOrigin: string): void;
}

export interface FrameListeners {
  /** The extension rendered what the frame shows. */
  onReady?(): void;
  /** The extension asks for a height, already bounded. */
  onResize?(height: number): void;
  /**
   * The extension did not say it rendered in time: the kernel renders
   * the block itself. Given only for shown frames.
   */
  onTimeout?(): void;
  /**
   * The caller says when the page of the frame loaded, with
   * FrameHandle.loaded: READY_TIMEOUT_MS counts from then, and the load
   * itself has LOAD_TIMEOUT_MS. Otherwise READY_TIMEOUT_MS counts from the
   * registration.
   */
  awaitsLoad?: boolean;
}

export interface DirEntry {
  name: string;
  dir: boolean;
  size: number;
}

/** What the host does on behalf of the frames. */
export interface HostServices {
  readFile(path: string): Promise<string>;
  listDir(path: string): Promise<DirEntry[]>;
  writeFile(path: string, content: string): Promise<void>;
  readBytes(path: string): Promise<Uint8Array>;
  writeBytes(path: string, bytes: Uint8Array): Promise<void>;
  /** The address where the server serves a published file of the workspace. */
  preview(path: string): Promise<string>;
  /**
   * Publishes the pending changes, has the server render a published page,
   * and writes the result at output, as the extension.
   */
  render(request: RenderRequest, output: string): Promise<{ path: string; size: number }>;
  /** The collections of files of the instance the person may read. */
  collections(): Promise<Collection[]>;
  collectionFiles(key: string): Promise<{ files: CollectionEntry[]; truncated: boolean }>;
  collectionRead(key: string, paths: string[]): Promise<CollectionContent[]>;
  conversation(): { seq: number; role: string; content: string; tool_name?: string; tool_status?: string }[];
  answer(interactionID: string, response: unknown): Promise<void>;
  cancel(interactionID: string): Promise<void>;
}

export interface HostError {
  code: string;
  message: string;
}

export class ExtensionCallError extends Error {
  readonly code: string;
  constructor(code: string, message: string) {
    super(message);
    this.code = code;
  }
}

interface FrameRecord {
  window: FrameWindow;
  extension: ExtensionInfo;
  context: FrameContext;
  listeners: FrameListeners;
  welcomed: boolean;
  ready: boolean;
  waiters: (() => void)[];
  readyTimer: ReturnType<typeof setTimeout> | null;
  /** The renderings the frame waits for: its calls do not expire meanwhile. */
  rendering: number;
}

interface PendingCall {
  frame: FrameRecord;
  resolve(value: unknown): void;
  reject(err: Error): void;
  timer: ReturnType<typeof setTimeout>;
}

export interface FrameHandle {
  /** Sends an event to the frame, once it said hello. */
  event(name: string, data: unknown): void;
  /** Replaces what the frame holds, for the next welcome and the checks. */
  update(context: Partial<FrameContext>): void;
  /** The page of the frame loaded: it has READY_TIMEOUT_MS to say it rendered. */
  loaded(): void;
  dispose(): void;
}

/** How many files of a collection one request reads. */
export const MAX_COLLECTION_PATHS = 256;

function collectionKey(key: unknown): string {
  if (typeof key !== "string" || !/^[a-z0-9][a-z0-9_-]{0,62}$/.test(key)) throw new ExtensionCallError("invalid_params", "Clé de collection invalide.");
  return key;
}

function optionalNumber(value: unknown, name: string): number | undefined {
  if (value === undefined || value === null) return undefined;
  if (typeof value !== "number" || !Number.isInteger(value) || value < 1) throw new ExtensionCallError("invalid_params", `${name} doit être un entier positif.`);
  return value;
}

/** The rendering a frame asks for. The server checks the rest. */
function renderRequest(method: string, params: Record<string, unknown>): RenderRequest {
  const path = framePath(params.path);
  if (method === "render.screenshot") {
    return {
      kind: "screenshot",
      path,
      width: optionalNumber(params.width, "width"),
      height: optionalNumber(params.height, "height"),
      full_page: params.full_page === true,
    };
  }
  if (params.paper !== undefined && typeof params.paper !== "string") throw new ExtensionCallError("invalid_params", "paper doit être une chaîne.");
  return { kind: "pdf", path, paper: params.paper as string | undefined, landscape: params.landscape === true };
}

/** Where a rendering is written: a PNG for a screenshot, a PDF for a print. */
function renderOutput(method: string, output: unknown): string {
  const path = framePath(output);
  const suffix = method === "render.screenshot" ? ".png" : ".pdf";
  if (!path.toLowerCase().endsWith(suffix)) throw new ExtensionCallError("invalid_params", `Le fichier produit doit finir par ${suffix}.`);
  return path;
}

/** The capability a request of a frame needs. */
export function requestCapability(method: string): string | null {
  switch (method) {
    case "files.read":
    case "files.list":
    case "files.readBytes":
      return "files.read";
    case "files.preview":
      return "preview";
    case "render.screenshot":
    case "render.pdf":
      return "render";
    case "files.write":
    case "files.writeBytes":
      return "files.write";
    case "conversation.read":
      return "conversation.read";
    case "collections.list":
    case "collections.files":
    case "collections.read":
      return "collections.read";
    case "interaction.answer":
    case "interaction.cancel":
      return "interactions";
    default:
      return null;
  }
}

/** The capability a call of the host needs. */
export function callCapability(method: string): string | null {
  switch (method) {
    case "tool":
      return "tools";
    case "compaction":
      return "compaction";
    case "action":
      return "actions";
    case "menu":
      return "menus";
    case "command":
      return "commands";
    default:
      return null;
  }
}

/**
 * The name of the tool of a request as its extension declares it. The
 * server records the name the model saw, "<extension>_<tool>".
 */
export function localTool(interaction: Pick<Interaction, "tool" | "extension">): string {
  const prefix = `${interaction.extension}_`;
  return interaction.tool.startsWith(prefix) ? interaction.tool.slice(prefix.length) : interaction.tool;
}

/** A request as a frame sees it: with the tool named the way the extension names it. */
export function forFrame(interaction: Interaction): Interaction {
  return { ...interaction, tool: localTool(interaction) };
}

export const has = (extension: ExtensionInfo | undefined, capability: string) => !!extension?.capabilities?.includes(capability);

/** A workspace path a frame may name: relative, without "..". */
function framePath(input: unknown, allowRoot = false): string {
  if (typeof input !== "string") throw new ExtensionCallError("invalid_params", "Le chemin doit être une chaîne.");
  const path = input.trim().replace(/^\.\/+/, "").replace(/\/+$/, "");
  if (path === "" && allowRoot) return "";
  if (!path || path.startsWith("/")) throw new ExtensionCallError("invalid_params", "Le chemin doit être relatif au workspace.");
  for (const segment of path.split("/")) {
    if (segment === "" || segment === "." || segment === ".." || /[\u0000-\u001f\u007f\\]/.test(segment)) {
      throw new ExtensionCallError("invalid_params", "Chemin invalide.");
    }
  }
  return path;
}

export class ExtensionHost {
  #services: HostServices;
  #frames = new Map<FrameWindow, FrameRecord>();
  /**
   * Windows that said hello before their frame was registered. A frame
   * inserted in the page starts loading at once, and a cached page can say
   * hello before the component that holds it registers it: the hello is
   * kept, and answered when the frame is registered.
   */
  #early = new WeakSet<object>();
  #background = new Map<string, FrameRecord>();
  #pending = new Map<string, PendingCall>();
  #next = 0;
  readonly callTimeoutMs: number;
  readonly readyTimeoutMs: number;
  readonly loadTimeoutMs: number;

  constructor(services: HostServices, options: { callTimeoutMs?: number; readyTimeoutMs?: number; loadTimeoutMs?: number } = {}) {
    this.#services = services;
    this.callTimeoutMs = options.callTimeoutMs ?? CALL_TIMEOUT_MS;
    this.readyTimeoutMs = options.readyTimeoutMs ?? READY_TIMEOUT_MS;
    this.loadTimeoutMs = options.loadTimeoutMs ?? LOAD_TIMEOUT_MS;
  }

  /** Listens to the messages of the window. Returns what stops listening. */
  attach(target: Pick<Window, "addEventListener" | "removeEventListener">): () => void {
    const listener = (event: MessageEvent) => this.handle(event);
    target.addEventListener("message", listener as EventListener);
    return () => target.removeEventListener("message", listener as EventListener);
  }

  /** Registers the window of a frame, before it loads. */
  register(window: FrameWindow, extension: ExtensionInfo, context: FrameContext, listeners: FrameListeners = {}): FrameHandle {
    const record: FrameRecord = { window, extension, context, listeners, welcomed: false, ready: false, waiters: [], readyTimer: null, rendering: 0 };
    this.#frames.set(window, record);
    const watch = (ms: number) => {
      if (!listeners.onTimeout || context.mode === "background") return;
      if (record.readyTimer) clearTimeout(record.readyTimer);
      record.readyTimer = setTimeout(() => {
        record.readyTimer = null;
        if (!record.ready && this.#frames.get(window) === record) {
          // A frame that missed its time is not heard any more.
          this.#frames.delete(window);
          listeners.onTimeout?.();
        }
      }, ms);
    };
    watch(listeners.awaitsLoad ? this.loadTimeoutMs : this.readyTimeoutMs);
    if (context.mode === "background") this.#background.set(extension.id, record);
    if (this.#early.has(window)) {
      this.#early.delete(window);
      this.#welcome(record);
    }

    return {
      event: (name, data) => {
        if (!record.welcomed || this.#frames.get(window) !== record) return;
        this.#post(record, { type: "event", name, data: name === "interaction" ? forFrame(data as Interaction) : data });
      },
      update: (next) => {
        record.context = { ...record.context, ...next };
      },
      loaded: () => {
        if (listeners.awaitsLoad && !record.ready && this.#frames.get(window) === record) watch(this.readyTimeoutMs);
      },
      dispose: () => {
        if (record.readyTimer) clearTimeout(record.readyTimer);
        if (this.#frames.get(window) === record) this.#frames.delete(window);
        if (this.#background.get(extension.id) === record) this.#background.delete(extension.id);
        for (const [id, pending] of this.#pending) {
          if (pending.frame === record) {
            clearTimeout(pending.timer);
            this.#pending.delete(id);
            pending.reject(new ExtensionCallError("unavailable", "Le cadre de l'extension a été fermé."));
          }
        }
      },
    };
  }

  /** Tells every frame that said hello that the theme changed. */
  theme(theme: Theme) {
    for (const record of this.#frames.values()) {
      if (record.welcomed) this.#post(record, { type: "event", name: "theme", data: theme });
    }
  }

  #post(record: FrameRecord, message: Record<string, unknown>) {
    // The frame has an opaque origin: no other target can name it. What
    // is sent is only what this extension is entitled to.
    record.window.postMessage({ lightness: PROTOCOL, ...message }, "*");
  }

  /** Handles a message event. Anything that is not from a registered frame is ignored. */
  handle(event: { source: unknown; origin?: string; data: unknown }): void {
    // A sandboxed frame without allow-same-origin has the origin "null".
    if (event.origin !== undefined && event.origin !== "null") return;
    const data = event.data as Record<string, unknown> | null;
    if (!data || typeof data !== "object" || data.lightness !== PROTOCOL || typeof data.type !== "string") return;
    const record = this.#frames.get(event.source as FrameWindow);
    if (!record) {
      // Only a hello is kept, and only its source: nothing is answered
      // until the application registers that very window.
      if (data.type === "hello" && event.source && typeof event.source === "object") this.#early.add(event.source);
      return;
    }

    switch (data.type) {
      case "hello":
        this.#welcome(record);
        return;
      case "ready":
        if (!record.welcomed || record.ready) return;
        record.ready = true;
        if (record.readyTimer) clearTimeout(record.readyTimer);
        record.readyTimer = null;
        record.listeners.onReady?.();
        return;
      case "resize": {
        if (!sized(record.context.mode)) return;
        const height = Number(data.height);
        if (!Number.isFinite(height)) return;
        record.listeners.onResize?.(Math.round(Math.min(MAX_FRAME_HEIGHT, Math.max(MIN_FRAME_HEIGHT, height))));
        return;
      }
      case "result": {
        const pending = this.#pending.get(String(data.id));
        // Only the frame that was called may answer the call.
        if (!pending || pending.frame !== record) return;
        clearTimeout(pending.timer);
        this.#pending.delete(String(data.id));
        if (data.ok) pending.resolve(data.result);
        else {
          const error = (data.error ?? {}) as Partial<HostError>;
          pending.reject(new ExtensionCallError(String(error.code ?? "extension_error"), String(error.message ?? "L'extension a renvoyé une erreur.")));
        }
        return;
      }
      case "request":
        if (!record.welcomed) return;
        void this.#answer(record, data);
        return;
    }
  }

  #welcome(record: FrameRecord) {
    record.welcomed = true;
    this.#post(record, {
      type: "welcome",
      context: {
        extension: record.extension.id,
        version: record.extension.version,
        sdk: SDK_VERSION,
        capabilities: record.extension.capabilities ?? [],
        theme: currentTheme(),
        ...record.context,
        interaction: record.context.interaction ? forFrame(record.context.interaction) : undefined,
      },
    });
    for (const waiter of record.waiters.splice(0)) waiter();
  }

  async #answer(record: FrameRecord, data: Record<string, unknown>) {
    const id = data.id;
    const method = String(data.method ?? "");
    const params = (data.params && typeof data.params === "object" ? data.params : {}) as Record<string, unknown>;
    try {
      const result = await this.#perform(record, method, params);
      this.#post(record, { type: "response", id, ok: true, result });
    } catch (err) {
      const error: HostError =
        err instanceof ExtensionCallError || err instanceof ApiError
          ? { code: err.code, message: err.message }
          : { code: "failed", message: err instanceof Error ? err.message : "L'opération a échoué." };
      this.#post(record, { type: "response", id, ok: false, error });
    }
  }

  async #perform(record: FrameRecord, method: string, params: Record<string, unknown>): Promise<unknown> {
    const capability = requestCapability(method);
    if (!capability) throw new ExtensionCallError("unknown_method", `Méthode inconnue : ${method}.`);
    if (!has(record.extension, capability)) {
      throw new ExtensionCallError("capability_denied", `L'extension « ${record.extension.name} » n'a pas la capacité « ${capability} ».`);
    }

    switch (method) {
      case "files.read": {
        const content = await this.#services.readFile(framePath(params.path));
        if (content.length > MAX_FILE_CHARS) throw new ExtensionCallError("too_large", "Ce fichier est trop grand pour une extension.");
        return content;
      }
      case "files.list":
        return await this.#services.listDir(framePath(params.path ?? "", true));
      case "files.readBytes": {
        const bytes = await this.#services.readBytes(framePath(params.path));
        if (bytes.length > MAX_FILE_BYTES) throw new ExtensionCallError("too_large", "Ce fichier dépasse 16 Mio, la limite d'une lecture par une extension.");
        return encodeBase64(bytes);
      }
      case "files.preview":
        return await this.#services.preview(framePath(params.path));
      case "render.screenshot":
      case "render.pdf": {
        const request = renderRequest(method, params);
        const output = renderOutput(method, params.output);
        record.rendering++;
        try {
          return await this.#services.render(request, output);
        } finally {
          record.rendering--;
        }
      }
      case "files.writeBytes": {
        if (typeof params.data !== "string") throw new ExtensionCallError("invalid_params", "Le contenu doit être une chaîne en base64.");
        if (params.data.length > Math.ceil(MAX_FILE_BYTES / 3) * 4) throw new ExtensionCallError("too_large", "Ce contenu dépasse 16 Mio.");
        let bytes: Uint8Array;
        try {
          bytes = decodeBase64(params.data);
        } catch {
          throw new ExtensionCallError("invalid_params", "Le contenu n'est pas du base64.");
        }
        await this.#services.writeBytes(framePath(params.path), bytes);
        return null;
      }
      case "files.write": {
        if (typeof params.content !== "string") throw new ExtensionCallError("invalid_params", "Le contenu doit être une chaîne.");
        if (params.content.length > MAX_FILE_CHARS) throw new ExtensionCallError("too_large", "Ce contenu est trop grand.");
        await this.#services.writeFile(framePath(params.path), params.content);
        return null;
      }
      case "conversation.read":
        return this.#services.conversation();
      case "collections.list":
        return await this.#services.collections();
      case "collections.files":
        return await this.#services.collectionFiles(collectionKey(params.key));
      case "collections.read": {
        const paths = params.paths;
        if (!Array.isArray(paths) || paths.length === 0 || paths.length > MAX_COLLECTION_PATHS || paths.some((p) => typeof p !== "string")) {
          throw new ExtensionCallError("invalid_params", "Une lecture porte sur 1 à 256 chemins.");
        }
        return await this.#services.collectionRead(collectionKey(params.key), paths as string[]);
      }
      case "interaction.answer":
      case "interaction.cancel": {
        const interaction = record.context.interaction;
        // A frame answers only the request it shows, and only while it waits.
        if (record.context.mode !== "interaction" || !interaction || interaction.extension !== record.extension.id) {
          throw new ExtensionCallError("not_allowed", "Ce cadre n'affiche aucune demande.");
        }
        if (interaction.status !== "pending") throw new ExtensionCallError("interaction_closed", "Cette demande est déjà close.");
        if (method === "interaction.answer") await this.#services.answer(interaction.id, params.response);
        else await this.#services.cancel(interaction.id);
        return null;
      }
    }
    return null;
  }

  /** True when the background frame of an extension said hello. */
  welcomed(extensionID: string): boolean {
    return !!this.#background.get(extensionID)?.welcomed;
  }

  /**
   * Calls the background frame of an extension. Rejects when the capability
   * is missing, when the frame is not there or does not answer in time, and
   * with the extension's own error.
   */
  async call(extension: ExtensionInfo, method: string, params: unknown, options: { timeoutMs?: number; signal?: AbortSignal } = {}): Promise<unknown> {
    const capability = callCapability(method);
    if (!capability || !has(extension, capability)) {
      throw new ExtensionCallError("capability_denied", `L'extension « ${extension.name} » n'a pas la capacité « ${capability ?? method} ».`);
    }
    const record = this.#background.get(extension.id);
    if (!record) throw new ExtensionCallError("unavailable", `L'extension « ${extension.name} » n'est pas chargée.`);

    const timeoutMs = options.timeoutMs ?? this.callTimeoutMs;
    const deadline = Date.now() + timeoutMs;

    if (!record.welcomed) {
      await new Promise<void>((resolve, reject) => {
        const timer = setTimeout(() => reject(new ExtensionCallError("timeout", `L'extension « ${extension.name} » ne répond pas.`)), timeoutMs);
        record.waiters.push(() => {
          clearTimeout(timer);
          resolve();
        });
      });
    }

    const id = `h${++this.#next}`;
    const started = Date.now();
    return await new Promise((resolve, reject) => {
      // A frame that waits for a rendering is not late: its call gets more
      // time, up to RENDER_CALL_TIMEOUT_MS.
      const expire = () => {
        const pending = this.#pending.get(id);
        if (!pending) return;
        if (record.rendering > 0 && Date.now() - started < RENDER_CALL_TIMEOUT_MS) {
          pending.timer = setTimeout(expire, 1000);
          return;
        }
        this.#pending.delete(id);
        reject(new ExtensionCallError("timeout", `L'extension « ${extension.name} » n'a pas répondu à temps.`));
      };
      this.#pending.set(id, { frame: record, resolve, reject, timer: setTimeout(expire, Math.max(0, deadline - Date.now())) });
      options.signal?.addEventListener(
        "abort",
        () => {
          const pending = this.#pending.get(id);
          if (!pending || !this.#pending.delete(id)) return;
          clearTimeout(pending.timer);
          reject(new DOMException("aborted", "AbortError"));
        },
        { once: true },
      );
      this.#post(record, { type: "call", id, method, params });
    });
  }
}

// ---- Contributions ------------------------------------------------------

/** Places of the interface a panel may fill. files and terminal are the kernel's panels; side is free. */
export const PANEL_SLOTS = ["files", "terminal", "side"] as const;
export type PanelSlot = (typeof PANEL_SLOTS)[number];

export interface PanelRef {
  extension: ExtensionInfo;
  panel: ExtensionSlot;
}

export interface SlotContent {
  /** The panel that replaces the kernel's, or holds the slot alone. */
  replace: PanelRef | null;
  /** Panels added after the content of the slot. */
  extra: PanelRef[];
  /** Exclusive claims that lost to a higher priority. */
  overruled: PanelRef[];
}

const byPriority = (extensions: ExtensionInfo[]) =>
  extensions
    .map((extension, index) => ({ extension, index }))
    .sort((a, b) => b.extension.priority - a.extension.priority || a.index - b.index)
    .map((e) => e.extension);

/**
 * Who fills each slot. An exclusive slot claimed by several extensions goes
 * to the highest priority; on a tie, to the first in the list the server
 * sent (EXT-02).
 */
export function resolvePanels(extensions: ExtensionInfo[]): Record<PanelSlot, SlotContent> {
  const slots = {} as Record<PanelSlot, SlotContent>;
  for (const slot of PANEL_SLOTS) slots[slot] = { replace: null, extra: [], overruled: [] };

  for (const extension of byPriority(extensions)) {
    if (!has(extension, "panels")) continue;
    for (const panel of extension.contributions.panels ?? []) {
      const slot: PanelSlot = (PANEL_SLOTS as readonly string[]).includes(panel.slot ?? "") ? (panel.slot as PanelSlot) : "side";
      const ref = { extension, panel };
      if (!panel.exclusive) slots[slot].extra.push(ref);
      else if (slots[slot].replace) slots[slot].overruled.push(ref);
      else slots[slot].replace = ref;
    }
  }
  return slots;
}

/** Entries of a list contribution (menus, actions) the extensions may show. */
export function entries(extensions: ExtensionInfo[], kind: "menus" | "actions"): PanelRef[] {
  const refs: PanelRef[] = [];
  for (const extension of byPriority(extensions)) {
    if (!has(extension, kind)) continue;
    for (const panel of extension.contributions[kind] ?? []) refs.push({ extension, panel });
  }
  return refs;
}

/** The extension that renders a tool call or a message of a role, if any. */
export function rendererFor(extensions: ExtensionInfo[], target: { tool?: string; role?: string }): ExtensionInfo | undefined {
  return byPriority(extensions).find(
    (extension) =>
      has(extension, "renderers") &&
      (extension.contributions.renderers ?? []).some((r) => (target.tool && r.tool === target.tool) || (target.role && r.role === target.role)),
  );
}

export interface ViewerRef {
  extension: ExtensionInfo;
  viewer: ExtensionViewer;
}

/**
 * The viewer that shows a file, if an extension has one for its suffix. The
 * highest priority wins; on a tie, the first in the list the server sent,
 * as for the exclusive panels. Suffixes are compared without regard to case.
 */
export function viewerFor(extensions: ExtensionInfo[], path: string): ViewerRef | undefined {
  const name = path.toLowerCase();
  for (const extension of byPriority(extensions)) {
    if (!has(extension, "viewers")) continue;
    for (const viewer of extension.contributions.viewers ?? []) {
      if ((viewer.suffixes ?? []).some((suffix) => suffix && name.endsWith(suffix.toLowerCase()))) return { extension, viewer };
    }
  }
  return undefined;
}

/** Extensions that need a hidden frame: for their tools, compaction, menus or actions. */
export function needsBackground(extension: ExtensionInfo): boolean {
  const c = extension.contributions;
  return (
    (has(extension, "tools") && (c.tools ?? []).some((t) => t.kind === "local")) ||
    (has(extension, "compaction") && !!c.compaction) ||
    (has(extension, "menus") && (c.menus ?? []).length > 0) ||
    (has(extension, "actions") && (c.actions ?? []).length > 0) ||
    (has(extension, "commands") && (c.commands ?? []).length > 0)
  );
}

/** The commands of the conversation the extensions answer, highest priority first. */
export function extensionCommands(extensions: ExtensionInfo[]): ChatCommand[] {
  return byPriority(extensions)
    .filter((e) => has(e, "commands"))
    .flatMap((e) =>
      (e.contributions.commands ?? []).map((c) => ({ name: c.name, description: c.description, hint: c.hint, source: "extension" as const, owner: e.id })),
    );
}

/** The extension that summarizes the conversation: the first with the capability. */
export function compactor(extensions: ExtensionInfo[]): ExtensionInfo | undefined {
  return byPriority(extensions).find((e) => has(e, "compaction") && !!e.contributions.compaction);
}

// ---- Preview ------------------------------------------------------------

/** How long before its end a preview token is no longer handed out. */
export const PREVIEW_MARGIN_MS = 60_000;

/**
 * The addresses of the preview of a workspace. One token serves every file:
 * it is asked for once, and again only when it comes close to its end.
 */
export class PreviewAddresses {
  #ask: () => Promise<{ base: string; expires_at: string }>;
  #now: () => number;
  #grant: { base: string; expires: number } | null = null;
  #pending: Promise<{ base: string; expires: number }> | null = null;

  constructor(ask: () => Promise<{ base: string; expires_at: string }>, now: () => number = () => Date.now()) {
    this.#ask = ask;
    this.#now = now;
  }

  async #current(): Promise<{ base: string; expires: number }> {
    if (this.#grant && this.#grant.expires - this.#now() > PREVIEW_MARGIN_MS) return this.#grant;
    // Frames that ask at the same moment share one request.
    this.#pending ??= this.#ask()
      .then((grant) => {
        const expires = Date.parse(grant.expires_at);
        this.#grant = { base: grant.base, expires: Number.isFinite(expires) ? expires : this.#now() };
        return this.#grant;
      })
      .finally(() => {
        this.#pending = null;
      });
    return this.#pending;
  }

  /** The address of a workspace path, each segment encoded. */
  async address(path: string): Promise<string> {
    const grant = await this.#current();
    return grant.base + path.split("/").map(encodeURIComponent).join("/");
  }
}

// ---- Compaction ---------------------------------------------------------

export interface CompactionApi {
  compaction(turnID: string): Promise<CompactionRequest>;
  proposeCompaction(turnID: string, extension: string, upToSeq: number, summary: string): Promise<void>;
}

export type CompactionOutcome = "none" | "not_needed" | "proposed" | "extension_failed" | "refused";

/**
 * Asks the extension that summarizes for a summary, when the kernel says
 * one is needed, and proposes it. Whatever fails, nothing more is done:
 * the next step falls back on the native strategy of the server (AC-07).
 */
export async function compactWithExtension(
  api: CompactionApi,
  host: Pick<ExtensionHost, "call">,
  extensions: ExtensionInfo[],
  turnID: string,
  timeoutMs = COMPACTION_TIMEOUT_MS,
): Promise<CompactionOutcome> {
  const extension = compactor(extensions);
  if (!extension) return "none";

  let request: CompactionRequest;
  try {
    request = await api.compaction(turnID);
  } catch {
    return "refused";
  }
  if (!request.needed || request.up_to_seq === undefined) return "not_needed";

  let summary: unknown;
  try {
    const result = await host.call(extension, "compaction", { request }, { timeoutMs });
    summary = typeof result === "string" ? result : (result as { summary?: unknown } | null)?.summary;
  } catch {
    return "extension_failed";
  }
  if (typeof summary !== "string" || !summary.trim()) return "extension_failed";

  try {
    await api.proposeCompaction(turnID, extension.id, request.up_to_seq, summary);
    return "proposed";
  } catch {
    return "refused";
  }
}

/** What a local tool of an extension returned, as the model reads it. */
export function toolContent(result: unknown): { content: string; status: "ok" | "error"; images?: string[] } {
  if (typeof result === "string") return { content: result, status: "ok" };
  if (result && typeof result === "object" && "content" in result) {
    const r = result as { content: unknown; status?: unknown; images?: unknown };
    const out: { content: string; status: "ok" | "error"; images?: string[] } = {
      content: typeof r.content === "string" ? r.content : JSON.stringify(r.content),
      status: r.status === "error" ? "error" : "ok",
    };
    // The server checks each path against the published files, and keeps
    // the first four it accepts.
    if (Array.isArray(r.images)) {
      const images = r.images.filter((p): p is string => typeof p === "string").slice(0, 16);
      if (images.length) out.images = images;
    }
    return out;
  }
  return { content: JSON.stringify(result ?? null), status: "ok" };
}

/**
 * When a shown frame may be revealed: once it said it is ready, and its
 * height has not changed for two animation frames. A frame shown at its
 * provisional height grows right after its first rendering; a click in
 * that moment can miss it (Chromium gives it to the embedding page while
 * the frame, in its own process, is resized), and the user loses it.
 */
export class FrameReveal {
  #ready = false;
  #revealed = false;
  #pending: number | null = null;
  readonly #schedule: (callback: () => void) => number;
  readonly #cancel: (id: number) => void;
  readonly #onReveal: () => void;

  constructor(onReveal: () => void, schedule = (cb: () => void) => requestAnimationFrame(cb), cancel = (id: number) => cancelAnimationFrame(id)) {
    this.#onReveal = onReveal;
    this.#schedule = schedule;
    this.#cancel = cancel;
  }

  get revealed(): boolean {
    return this.#revealed;
  }

  ready() {
    if (this.#disposed) return;
    this.#ready = true;
    this.#settle();
  }

  /** The frame asked for another height: the wait starts again. */
  resized() {
    if (this.#ready) this.#settle();
  }

  /** The frame is gone: nothing is revealed any more. */
  dispose() {
    this.#disposed = true;
    this.#stop();
  }

  #disposed = false;

  #stop() {
    if (this.#pending !== null) this.#cancel(this.#pending);
    this.#pending = null;
  }

  #settle() {
    if (this.#revealed || this.#disposed) return;
    this.#stop();
    this.#pending = this.#schedule(() => {
      this.#pending = this.#schedule(() => {
        this.#pending = null;
        this.#revealed = true;
        this.#onReveal();
      });
    });
  }
}
