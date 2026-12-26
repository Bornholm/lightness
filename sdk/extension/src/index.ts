// @lightness/extension-sdk: the public SDK of the Web extensions of
// lightness. An extension runs in a sandboxed frame without network nor
// origin; this module speaks the protocol of its host (version 1) and is
// all an extension needs. See README.md.
//
// Copyright the lightness authors, licensed under the GNU AGPL v3 or later.

export const PROTOCOL = 1;
export const SDK_VERSION = "1";

export type Capability =
  | "tools"
  | "interactions"
  | "compaction"
  | "panels"
  | "menus"
  | "actions"
  | "renderers"
  | "files.read"
  | "files.write"
  | "conversation.read"
  | "viewers"
  | "preview"
  | "context"
  | "collections.read"
  | "commands"
  | "render";

/** What a command of the conversation returns: a notice for the user, a message for the agent, both or neither. */
export type CommandResult = void | { notice?: string; prompt?: string };

/** A collection of files the instance holds for the extensions. */
export interface Collection {
  key: string;
  name: string;
  description: string;
  /** What it holds, for the extensions that look for it: "design" for one. May be empty. */
  kind: string;
}

export interface CollectionEntry {
  path: string;
  size: number;
}

/**
 * A file read from a collection: text when it is UTF-8, base64 otherwise,
 * empty for an empty file, or error: "not_found", or "too_large" past
 * 4 MiB. The host answers "over_budget" for a file past the 16 MiB of one
 * request; collections.read asks for it again, so it never returns it.
 */
export interface CollectionContent {
  path: string;
  text?: string;
  base64?: string;
  empty?: boolean;
  error?: "not_found" | "too_large" | "over_budget";
}

export type InteractionStatus = "pending" | "answered" | "cancelled" | "shown";

/** A request shown in the conversation. The kernel stores it; the extension renders it. */
export interface Interaction<Request = any, Response = any> {
  id: string;
  turn_id: string;
  call_id: string;
  extension: string;
  /** The tool as the extension names it, without the prefix the model sees. */
  tool: string;
  renderer_version: string;
  blocking: boolean;
  request: Request;
  /** What an answer must match, for a blocking request. */
  schema?: unknown;
  response?: Response;
  status: InteractionStatus;
}

export interface Slot {
  id: string;
  title: string;
  slot?: string;
  exclusive?: boolean;
}

export type Mode = "background" | "interaction" | "panel" | "renderer" | "viewer";

/** The file a viewer frame shows, and the viewer of the manifest that shows it. */
export interface ViewerContext {
  id: string;
  title: string;
  path: string;
}

/** What the host told the frame when it connected. */
/** The theme of the interface around the frame. */
export type Theme = "light" | "dark";

export interface Context {
  extension: string;
  version: string;
  sdk: string;
  capabilities: Capability[];
  mode: Mode;
  /** The theme of the interface when the frame was welcomed. */
  theme?: Theme;
  interaction?: Interaction;
  panel?: Slot;
  renderer?: { kind: "tool" | "message"; name: string; data: unknown };
  viewer?: ViewerContext;
}

export interface DirEntry {
  name: string;
  dir: boolean;
  size: number;
}

export interface ConversationEntry {
  seq: number;
  role: string;
  content: string;
  tool_name?: string;
  tool_status?: string;
}

export interface CompactionRequest {
  needed: boolean;
  up_to_seq: number;
  previous?: string;
  messages: { role: string; content: string }[];
  /** The summary must fit in about this many tokens. */
  max_tokens: number;
}

/** A tool result: a string, or a content with a status. */
/**
 * What a tool answers. images lists up to 4 PNG, JPEG or WebP pictures of
 * the workspace the result shows, such as a screenshot the tool wrote: a
 * model that accepts images sees them.
 */
export type ToolResult = string | { content: string; status?: "ok" | "error"; images?: string[] };

/** A screenshot of a published page, in a window of width×height CSS pixels (1280×800 by default). */
export interface ScreenshotOptions {
  width?: number;
  height?: number;
  /** The whole page instead of the window. */
  full_page?: boolean;
}

/** A PDF of a published page. Without paper, the page decides with its CSS @page size, A4 when it says nothing. */
export interface PrintOptions {
  paper?: "A3" | "A4" | "A5" | "Letter" | "Legal";
  landscape?: boolean;
}

/** An error of the host: a refused capability, a refused answer, a timeout. */
export class LightnessError extends Error {
  readonly code: string;
  constructor(code: string, message: string) {
    super(message);
    this.name = "LightnessError";
    this.code = code;
  }
}

export interface InteractionView {
  /** Set when the server refused the last answer: its message. */
  error?: string;
}

export interface Lightness {
  readonly context: Context;
  /** True when the administrator approved the capability. */
  has(capability: Capability): boolean;

  /**
   * Renders the requests of a tool of this extension. The function is
   * called when the frame shows such a request, then again each time it
   * changes (answered, cancelled, refused answer): it draws the whole view.
   */
  onInteraction<Request = any, Response = any>(tool: string, render: (interaction: Interaction<Request, Response>, view: InteractionView) => void | Promise<void>): void;
  /** Answers the request this frame shows. Rejects with code invalid_response when the server refuses it. */
  answer(response: unknown): Promise<void>;
  /** Closes the request this frame shows without answering. */
  cancel(): Promise<void>;

  /** Handles a local tool of the manifest. What it returns goes to the model. */
  registerTool(name: string, handler: (args: any) => ToolResult | Promise<ToolResult>): void;
  /** Writes the summary of the older part of the conversation. */
  onCompaction(handler: (request: CompactionRequest) => string | Promise<string>): void;
  /** Renders a panel of the manifest. */
  panel(id: string, render: (panel: Slot) => void | Promise<void>): void;
  /** Renders a tool call (name of the tool) or a message (role) the manifest declares a renderer for. */
  renderer(name: string, render: (data: any) => void | Promise<void>): void;
  /** Handles an action of the action bar. What it returns as { notice } is shown to the user. */
  onAction(id: string, handler: () => void | { notice?: string } | Promise<void | { notice?: string }>): void;
  /** Handles an entry of the menu. */
  onMenu(id: string, handler: () => void | { notice?: string } | Promise<void | { notice?: string }>): void;
  /**
   * Answers a command of the conversation the manifest declares: the user
   * typed "/name args". What it returns as { notice } is shown to the user,
   * and { prompt } is sent to the agent as the user's message.
   */
  onCommand(name: string, handler: (args: string) => CommandResult | Promise<CommandResult>): void;
  /**
   * Shows a file in the editor, for a viewer of the manifest. render is
   * called once when the frame opens on such a file, then again each time
   * the host sends the event "file": the file changed, or a revision was
   * published. A viewer fills its area: it never asks for a height.
   */
  viewer(id: string, render: (file: { path: string }) => void | Promise<void>): void;

  readonly files: {
    read(path: string): Promise<string>;
    list(path?: string): Promise<DirEntry[]>;
    /** Writes as a plugin: the file must be new, or read by the agent in its current version. */
    write(path: string, content: string): Promise<void>;
    /** Reads a file as bytes, 16 MiB at most (code too_large beyond). Needs files.read. */
    readBytes(path: string): Promise<Uint8Array>;
    /** Writes bytes as a plugin, 16 MiB at most, under the same rule as write. Needs files.write. */
    writeBytes(path: string, bytes: Uint8Array): Promise<void>;
    /**
     * The address where the server serves the last published revision of a
     * file, "/preview/<token>/<path>": the relative links of a page work from
     * there. Needs preview.
     */
    preview(path: string): Promise<string>;
    /**
     * Calls the handler each time the files of the workspace changed: the
     * host sends the event "files" to the panels of an extension that has
     * files.read when a revision is published.
     */
    onChange(handler: () => void): void;
  };
  readonly conversation: {
    read(): Promise<ConversationEntry[]>;
  };
  /**
   * Renders a page of the workspace on the server, in a browser: the host
   * publishes the pending changes first, then writes the result at output
   * as a plugin. Only HTML pages and SVG pictures are rendered. Needs
   * render, and a rendering service on the instance.
   */
  readonly render: {
    /** Writes a PNG at output, which ends with .png. */
    screenshot(path: string, output: string, options?: ScreenshotOptions): Promise<{ path: string; size: number }>;
    /** Writes a PDF at output, which ends with .pdf. */
    pdf(path: string, output: string, options?: PrintOptions): Promise<{ path: string; size: number }>;
  };
  /**
   * The collections of files the instance holds for the extensions: those
   * an administrator turned on and the role of the person may read. They
   * are read-only. Needs collections.read.
   */
  readonly collections: {
    list(): Promise<Collection[]>;
    /** The files of a collection, sorted. truncated: it holds more than 50,000. */
    files(key: string): Promise<{ files: CollectionEntry[]; truncated: boolean }>;
    /** Reads files by their path in the collection, in as many requests as needed. */
    read(key: string, paths: string[]): Promise<CollectionContent[]>;
  };

  /** Tells the host the height of the content, or of the document when omitted. */
  resize(height?: number): void;
}

type Handler = (...args: any[]) => any;

interface Outgoing {
  resolve(value: any): void;
  reject(err: Error): void;
}

/**
 * The height of the document. scrollHeight is never less than the height of
 * the frame, so a content that got shorter is measured on the root.
 */
function contentHeight(): number {
  const root = document.documentElement;
  return root.scrollHeight > window.innerHeight ? root.scrollHeight : root.offsetHeight;
}

class Client implements Lightness {
  context!: Context;
  #parent: Window;
  #next = 0;
  #outgoing = new Map<string, Outgoing>();
  #tools = new Map<string, Handler>();
  #actions = new Map<string, Handler>();
  #menus = new Map<string, Handler>();
  #commands = new Map<string, Handler>();
  #compaction: Handler | null = null;
  #fileHandlers: (() => void)[] = [];
  #interaction: InteractionView = {};
  #rendered = false;
  #lastHeight = 0;

  constructor(parent: Window) {
    this.#parent = parent;
  }

  post(message: Record<string, unknown>) {
    // The host is the parent window. The frame has an opaque origin and
    // does not know the host's: what it sends is meant for its host only.
    this.#parent.postMessage({ lightness: PROTOCOL, ...message }, "*");
  }

  has(capability: Capability): boolean {
    return this.context.capabilities.includes(capability);
  }

  request<T>(method: string, params: Record<string, unknown> = {}): Promise<T> {
    const id = `f${++this.#next}`;
    return new Promise<T>((resolve, reject) => {
      this.#outgoing.set(id, { resolve, reject });
      this.post({ type: "request", id, method, params });
    });
  }

  receive(data: Record<string, unknown>) {
    switch (data.type) {
      case "response": {
        const outgoing = this.#outgoing.get(String(data.id));
        if (!outgoing) return;
        this.#outgoing.delete(String(data.id));
        if (data.ok) outgoing.resolve(data.result);
        else {
          const error = (data.error ?? {}) as { code?: string; message?: string };
          outgoing.reject(new LightnessError(error.code ?? "failed", error.message ?? "Refusé par l'hôte."));
        }
        return;
      }
      case "call":
        void this.#call(String(data.id), String(data.method), (data.params ?? {}) as Record<string, any>);
        return;
      case "event":
        if (data.name === "interaction" && this.context.interaction) {
          this.context = { ...this.context, interaction: data.data as Interaction };
          this.#interaction = {};
          void this.#renderInteraction();
        } else if (data.name === "error" && this.context.interaction) {
          this.#interaction = { error: String((data.data as { message?: string })?.message ?? "") };
          void this.#renderInteraction();
        } else if (data.name === "file" && this.context.mode === "viewer" && this.context.viewer) {
          const path = (data.data as { path?: unknown } | null)?.path;
          if (typeof path === "string" && path) this.context = { ...this.context, viewer: { ...this.context.viewer, path } };
          void this.#renderViewer();
        } else if (data.name === "files") {
          for (const handler of this.#fileHandlers) handler();
        } else if (data.name === "theme") {
          this.context = { ...this.context, theme: data.data === "dark" ? "dark" : "light" };
          applyTheme(this.context.theme);
        }
        return;
    }
  }

  async #call(id: string, method: string, params: Record<string, any>) {
    try {
      let handler: Handler | null | undefined;
      let args: unknown;
      switch (method) {
        case "tool":
          handler = this.#tools.get(params.name);
          args = params.arguments;
          break;
        case "compaction":
          handler = this.#compaction;
          args = params.request;
          break;
        case "action":
          handler = this.#actions.get(params.id);
          break;
        case "menu":
          handler = this.#menus.get(params.id);
          break;
        case "command":
          handler = this.#commands.get(params.name);
          args = typeof params.args === "string" ? params.args : "";
          break;
      }
      if (!handler) throw new LightnessError("not_handled", `Rien ne traite « ${method} ${params.name ?? params.id ?? ""} » dans cette extension.`);
      const result = await handler(args);
      this.post({ type: "result", id, ok: true, result: result ?? null });
    } catch (err) {
      const code = err instanceof LightnessError ? err.code : "extension_error";
      this.post({ type: "result", id, ok: false, error: { code, message: err instanceof Error ? err.message : String(err) } });
    }
  }

  // ---- Shown frames ------------------------------------------------

  #interactionRender: { tool: string; render: Handler } | null = null;

  async #renderInteraction() {
    const interaction = this.context.interaction;
    const entry = this.#interactionRender;
    if (!interaction || !entry || entry.tool !== interaction.tool) return;
    await entry.render(interaction, this.#interaction);
    this.#shown();
  }

  #shown() {
    // The height first: the host reveals the frame once it is ready, and a
    // frame revealed before its height would grow under the pointer.
    this.resize();
    if (!this.#rendered) {
      this.#rendered = true;
      this.post({ type: "ready" });
    }
  }

  onInteraction(tool: string, render: Handler) {
    this.#interactionRender = { tool, render };
    if (this.context.mode === "interaction" && this.context.interaction?.tool === tool) void this.#renderInteraction();
  }

  async answer(response: unknown): Promise<void> {
    try {
      await this.request("interaction.answer", { response });
    } catch (err) {
      if (err instanceof LightnessError && err.code === "invalid_response") {
        this.#interaction = { error: err.message };
      }
      throw err;
    }
  }

  async cancel(): Promise<void> {
    await this.request("interaction.cancel");
  }

  registerTool(name: string, handler: Handler) {
    this.#tools.set(name, handler);
  }

  onCompaction(handler: Handler) {
    this.#compaction = handler;
  }

  panel(id: string, render: Handler) {
    if (this.context.mode !== "panel" || this.context.panel?.id !== id) return;
    void Promise.resolve(render(this.context.panel)).then(() => this.#shown());
  }

  renderer(name: string, render: Handler) {
    if (this.context.mode !== "renderer" || this.context.renderer?.name !== name) return;
    void Promise.resolve(render(this.context.renderer.data)).then(() => this.#shown());
  }

  #viewerRender: Handler | null = null;

  viewer(id: string, render: Handler) {
    if (this.context.mode !== "viewer" || this.context.viewer?.id !== id) return;
    this.#viewerRender = render;
    void this.#renderViewer();
  }

  async #renderViewer() {
    const viewer = this.context.viewer;
    if (!viewer || !this.#viewerRender) return;
    await this.#viewerRender({ path: viewer.path });
    this.#shown();
  }

  onAction(id: string, handler: Handler) {
    this.#actions.set(id, handler);
  }

  onMenu(id: string, handler: Handler) {
    this.#menus.set(id, handler);
  }

  onCommand(name: string, handler: Handler) {
    this.#commands.set(name, handler);
  }

  files = {
    read: (path: string) => this.request<string>("files.read", { path }),
    list: (path = "") => this.request<DirEntry[]>("files.list", { path }),
    write: async (path: string, content: string) => {
      await this.request("files.write", { path, content });
    },
    readBytes: async (path: string) => decodeBase64(await this.request<string>("files.readBytes", { path })),
    writeBytes: async (path: string, bytes: Uint8Array) => {
      await this.request("files.writeBytes", { path, data: encodeBase64(bytes) });
    },
    preview: (path: string) => this.request<string>("files.preview", { path }),
    onChange: (handler: () => void) => {
      this.#fileHandlers.push(handler);
    },
  };

  conversation = {
    read: () => this.request<ConversationEntry[]>("conversation.read"),
  };

  render = {
    screenshot: (path: string, output: string, options: ScreenshotOptions = {}) =>
      this.request<{ path: string; size: number }>("render.screenshot", { ...options, path, output }),
    pdf: (path: string, output: string, options: PrintOptions = {}) => this.request<{ path: string; size: number }>("render.pdf", { ...options, path, output }),
  };

  collections = {
    list: () => this.request<Collection[]>("collections.list"),
    files: (key: string) => this.request<{ files: CollectionEntry[]; truncated: boolean }>("collections.files", { key }),
    read: async (key: string, paths: string[]) => {
      const read = new Map<string, CollectionContent>();
      let pending = [...new Set(paths)];
      // The host reads 256 files a request, and a request answers 16 MiB:
      // what it left out for that reason is asked again.
      while (pending.length > 0) {
        const again: string[] = [];
        for (const file of await this.request<CollectionContent[]>("collections.read", { key, paths: pending.slice(0, 256) })) {
          if (file.error === "over_budget") again.push(file.path);
          else read.set(file.path, file);
        }
        const rest = [...again, ...pending.slice(256)];
        // Nothing was read: stop rather than ask the same thing forever.
        if (rest.length === pending.length) {
          for (const path of rest) read.set(path, { path, error: "too_large" as const });
          break;
        }
        pending = rest;
      }
      return paths.map((path): CollectionContent => read.get(path) ?? { path, error: "not_found" });
    },
  };

  resize(height?: number) {
    // A viewer fills its area: its height is the host's.
    if (this.context.mode === "background" || this.context.mode === "viewer") return;
    const value = Math.ceil(height ?? contentHeight());
    if (value === this.#lastHeight) return;
    this.#lastHeight = value;
    this.post({ type: "resize", height: value });
  }

  watchSize() {
    if (this.context.mode === "background" || this.context.mode === "viewer" || typeof ResizeObserver !== "function") return;
    new ResizeObserver(() => this.resize()).observe(document.documentElement);
  }
}

function decodeBase64(data: string): Uint8Array {
  const binary = atob(data);
  const bytes = new Uint8Array(binary.length);
  for (let i = 0; i < binary.length; i++) bytes[i] = binary.charCodeAt(i);
  return bytes;
}

function encodeBase64(bytes: Uint8Array): string {
  let binary = "";
  for (let off = 0; off < bytes.length; off += 0x8000) binary += String.fromCharCode(...bytes.subarray(off, off + 0x8000));
  return btoa(binary);
}

let connecting: Promise<Lightness> | null = null;

/**
 * Puts the theme of the interface on the root of the frame: data-theme for
 * the styles of the extension, and color-scheme so that the frame stays
 * transparent over the page and its controls follow. A frame whose scheme
 * differs from the page gets an opaque backdrop from the browser.
 */
function applyTheme(theme: Theme | undefined) {
  if (typeof document === "undefined" || !theme) return;
  document.documentElement.dataset.theme = theme;
  document.documentElement.style.colorScheme = theme;
}

/**
 * Connects to the host. Resolves once the host sent the context of this
 * frame; rejects when the page is not in a lightness frame.
 */
export function connect(options: { timeoutMs?: number } = {}): Promise<Lightness> {
  if (connecting) return connecting;
  connecting = new Promise<Lightness>((resolve, reject) => {
    if (typeof window === "undefined" || window.parent === window) {
      reject(new LightnessError("no_host", "Cette page doit s'ouvrir dans lightness."));
      return;
    }
    const client = new Client(window.parent);
    let welcomed = false;
    let retry: ReturnType<typeof setTimeout> | null = null;
    const timer = setTimeout(() => {
      if (welcomed) return;
      if (retry) clearTimeout(retry);
      reject(new LightnessError("timeout", "L'hôte n'a pas répondu."));
    }, options.timeoutMs ?? 10_000);

    window.addEventListener("message", (event: MessageEvent) => {
      // Only the host speaks to the frame.
      if (event.source !== window.parent) return;
      const data = event.data as Record<string, unknown> | null;
      if (!data || typeof data !== "object" || data.lightness !== PROTOCOL) return;
      if (data.type === "welcome") {
        // The first welcome counts: a later one answers a repeated hello.
        if (welcomed) return;
        welcomed = true;
        client.context = data.context as Context;
        applyTheme(client.context.theme);
        clearTimeout(timer);
        if (retry) clearTimeout(retry);
        client.watchSize();
        resolve(client);
        return;
      }
      if (welcomed) client.receive(data);
    });

    // The hello is said again until the host answers: the host may not know
    // this frame yet when the page has loaded.
    let delay = 50;
    const hello = () => {
      if (welcomed) return;
      client.post({ type: "hello", sdk: SDK_VERSION });
      retry = setTimeout(hello, delay);
      delay = Math.min(delay * 2, 1000);
    };
    hello();
  });
  return connecting;
}
