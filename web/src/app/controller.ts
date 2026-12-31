// The state of the workspace page and what the user can do with it. The
// components read it and call its methods; it calls them back on change.

import { HardnessWorker } from "../vendor/hardness/hardness-async.js";
import { modelNotice } from "../lib/objects";
import { watchTheme } from "../lib/theme";
import workerURL from "../vendor/hardness/hardness-worker.js?worker&url";
import { type Activity, Api, ApiError, type InteractionOutcome } from "../lib/api";
import { compactor, compactWithExtension, ExtensionHost, extensionCommands, has, PreviewAddresses, toolContent, type DirEntry, type PanelRef } from "../lib/extensions";
import { warm } from "../lib/download";
import { encodeBase64, HOME, manifestToSnapshot, toShell, toWorkspace, type ShellSnapshot } from "../lib/files";
import { loadShellModules, shellTools } from "../lib/modules";
import { saveProducedFile } from "../lib/produced";
import { Publisher, type SaveState, uploadPercent } from "../lib/publisher";
import { Shell } from "../lib/shell";
import { syncNotice } from "../lib/sync";
import { clip, runLocalTool, type ExecResult, type ToolOutcome } from "../lib/tools";
import { TurnRunner, type Confirmation, type ConfirmRequest } from "../lib/turn";
import type { CatalogEntry, ExtensionInfo, Interaction, Mark, Message, ObjectsState, ProducedFile, SandboxConfig, Tool, ToolCall, Turn, Workspace, WorkspaceObjects } from "../lib/types";
import { BUILTIN, commandFiles, mergeCommands, parseCommand, unescapeSlash, type ChatCommand, type Invocation } from "../lib/commands";

export interface Notice {
  kind: "info" | "ok" | "warn" | "danger";
  text: string;
  link?: { href: string; label: string };
  /** Points at the model picker. */
  pickModel?: boolean;
  /** The commands /help lists. */
  commands?: ChatCommand[];
  /** Files removed from the folder, waiting for the user to confirm. */
  confirmRemovals?: number;
}

export interface FileRow {
  /** Workspace path. */
  path: string;
  name: string;
  depth: number;
  dir: boolean;
  size: number;
  /** Changed since the last published revision. */
  unsaved: boolean;
  /** The percentage sent, while the file is on its way to the server. */
  uploading?: number;
}

export interface TerminalLine {
  id: number;
  kind: "command" | "stdout" | "stderr" | "status";
  text: string;
}

export interface PageConfig {
  workspace: string;
  /** The name of the workspace, shown while it opens. */
  name?: string;
  /** The size of the shell once decoded, 0 when unknown. */
  shellSize?: number;
  csrf: string;
  user: string;
  role: string;
  admin: boolean;
  /** The first steps the page has to report, among "tour" and "file". */
  onboarding?: string[];
}

/** A server action waiting for the user's decision (SRV-04). */
export interface PendingConfirmation {
  call: ToolCall;
  tool: Tool;
  /** The previous attempt lost its connection: its outcome is not known. */
  retry: boolean;
}

/** A file a server tool returned. It lives in this tab until it is saved. */
export interface OfferedFile {
  key: string;
  callID: string;
  turnID: string;
  file: ProducedFile;
  /** Where it was saved, once it is. */
  savedAt?: string;
  error?: string;
  busy?: boolean;
}

const LEASE_RENEWAL_MS = 30_000;

/** Bytes of base64 data. */
function decodeBase64(data: string): Uint8Array {
  const binary = atob(data);
  const bytes = new Uint8Array(binary.length);
  for (let i = 0; i < binary.length; i++) bytes[i] = binary.charCodeAt(i);
  return bytes;
}

function holderFor(workspace: string): string {
  // The holder survives a reload of the tab, so a turn this tab left
  // running is recognised as its own and closed when it reopens.
  const key = `lightness.holder.${workspace}`;
  try {
    const existing = sessionStorage.getItem(key);
    if (existing) return existing;
    const created = crypto.randomUUID();
    sessionStorage.setItem(key, created);
    return created;
  } catch {
    return crypto.randomUUID();
  }
}

export type LoadStep = "session" | "files" | "shell";

/** The shell, the heaviest file of the page. */
const SHELL_URL = "/app/lightness.wasm";

export class Controller {
  readonly config: PageConfig;
  readonly api: Api;
  readonly holder: string;

  phase: "loading" | "ready" | "failed" = "loading";
  loadError = "";
  /** What opening the workspace waits for, and how far each part is. */
  loading: { step: LoadStep; files?: { done: number; total: number }; shellBytes: number; shellReady: boolean } = {
    step: "session",
    shellBytes: 0,
    shellReady: false,
  };

  workspace!: Workspace;
  models: CatalogEntry[] = [];
  objects: WorkspaceObjects = { kinds: [], held: [] };
  /** What the user may make a public link of. */
  sharing = { conversation: false, file: false };
  /** A choice of objects is on its way. */
  choosing = false;
  tools: Tool[] = [];
  sandbox: SandboxConfig = {};
  messages: Message[] = [];
  /** Where the user reset or compacted the conversation. */
  marks: Mark[] = [];
  /** A command of the conversation is running. */
  commanding = false;
  /** The commands of the conversation the server expands. */
  serverCommands: ChatCommand[] = [];
  turn: Turn | null = null;
  draft: string | null = null;
  /** What the model does before its answer is whole. */
  activity: Activity | null = null;
  runningCall: string | null = null;
  sending = false;
  stopping = false;
  notice: Notice | null = null;
  /** A synchronisation with the folder runs. */
  syncing = false;
  #syncAsked = false;
  terminal: TerminalLine[] = [];
  terminalBusy = false;
  /** First messages the template suggests, with an empty conversation. */
  starters: string[] = [];
  /** A text to put in the message field. n tells two requests apart. */
  prefill: { text: string; n: number } | null = null;
  #stepsLeft: Set<string>;

  /** The Web extensions this tab runs, highest priority first. */
  extensions: ExtensionInfo[] = [];
  /** Every request shown in the conversation. */
  interactions: Interaction[] = [];
  /** What the server said of the last answer to a request, by interaction. */
  interactionErrors: Record<string, string> = {};
  /** Requests whose answer is being sent. */
  interactionBusy: Record<string, boolean> = {};
  /** Server actions waiting for the user's decision, by call. */
  confirmations: Record<string, PendingConfirmation> = {};
  /** Files server tools returned during this visit. */
  offered: OfferedFile[] = [];
  readonly host: ExtensionHost;
  #confirmWaiters = new Map<string, { resolve(decision: Confirmation): void; reject(err: unknown): void }>();
  #detachHost: (() => void) | null = null;
  #previews: PreviewAddresses;

  publisher!: Publisher;
  shell!: Shell;
  #worker: HardnessWorker | null = null;
  #runner: TurnRunner | null = null;
  #renewal: ReturnType<typeof setInterval> | null = null;
  #listeners = new Set<() => void>();
  #lineID = 0;
  #frame = 0;

  constructor(config: PageConfig) {
    this.config = config;
    this.#stepsLeft = new Set(config.onboarding ?? []);
    this.api = new Api(config.workspace, config.csrf);
    this.api.onUnauthenticated = () => {
      window.location.assign("/login");
    };
    this.holder = holderFor(config.workspace);
    this.#previews = new PreviewAddresses(() => this.api.preview());
    this.host = new ExtensionHost({
      readFile: async (path) => (await this.shell.run({ op: "read_file", path: toShell(path) }, "plugin")).content ?? "",
      listDir: async (path) => {
        const response = await this.shell.run({ op: "list_dir", path: toShell(path) }, "plugin");
        return ((response.entries ?? []) as { name: string; is_dir: boolean; size: number }[]).map((e): DirEntry => ({ name: e.name, dir: !!e.is_dir, size: e.size ?? 0 }));
      },
      writeFile: async (path, content) => {
        if (!this.writer) throw new Error("Ce workspace est en lecture seule dans cet onglet.");
        // As a plugin: the file must be new, or read by the agent in its
        // current version (write after read).
        await this.shell.run({ op: "write_file", path: toShell(path), content }, "plugin");
        void this.publisher.publish("agent");
      },
      writeBytes: async (path, bytes) => {
        if (!this.writer) throw new Error("Ce workspace est en lecture seule dans cet onglet.");
        await this.shell.run({ op: "write_bytes", path: toShell(path), data: encodeBase64(bytes) }, "plugin");
        await this.#knownToAgent(path);
        void this.publisher.publish("agent");
      },
      readBytes: async (path) => decodeBase64((await this.shell.run({ op: "read_bytes", path: toShell(path) }, "plugin")).data ?? ""),
      preview: (path) => this.#previews.address(path),
      render: async (request, output) => {
        if (!this.writer) throw new Error("Ce workspace est en lecture seule dans cet onglet.");
        // The server renders the published files: what the agent just
        // wrote is published first.
        const saved = await this.publisher.publish("agent");
        if (!saved && this.publisher.state.kind !== "saved") {
          const state = this.publisher.state;
          throw new Error(`les fichiers n'ont pas pu être publiés avant le rendu${"reason" in state && state.reason ? ` : ${state.reason}` : ""}`);
        }
        const signal = this.#toolSignal ?? undefined;
        const { bytes } = await this.api.render(request, signal);
        // Stopped meanwhile: nothing is written.
        if (signal?.aborted) throw new DOMException("aborted", "AbortError");
        await this.shell.run({ op: "write_bytes", path: toShell(output), data: encodeBase64(bytes) }, "plugin");
        await this.#knownToAgent(output);
        // Stopped while writing: the file stays local, unpublished.
        if (signal?.aborted) throw new DOMException("aborted", "AbortError");
        void this.publisher.publish("agent");
        return { path: output, size: bytes.length };
      },
      collections: async () => (await this.api.collections()).collections,
      collectionFiles: (key) => this.api.collectionFiles(key),
      collectionRead: async (key, paths) => (await this.api.collectionRead(key, paths)).files,
      conversation: () =>
        this.messages.map((m) => ({ seq: m.seq, role: m.role, content: m.content, tool_name: m.tool_name, tool_status: m.tool_status })),
      answer: (id, response) => this.answerInteraction(id, response),
      cancel: (id) => this.cancelInteraction(id),
    });
  }

  subscribe(listener: () => void): () => void {
    this.#listeners.add(listener);
    return () => this.#listeners.delete(listener);
  }

  /** Tells the components, at most once per frame. */
  emit() {
    if (this.#frame) return;
    const run = () => {
      this.#frame = 0;
      for (const listener of this.#listeners) listener();
      // A synchronisation asked during an answer starts once it ends.
      if (this.#syncAsked && !this.busy && this.turn?.status !== "running") {
        this.#syncAsked = false;
        void this.syncFolder();
      }
    };
    this.#frame = typeof requestAnimationFrame === "function" ? requestAnimationFrame(run) : (setTimeout(run, 0) as unknown as number);
  }

  get save(): SaveState {
    return this.publisher?.state ?? { kind: "saving", revision: 0 };
  }

  get writer(): boolean {
    return !!this.publisher?.writer;
  }

  get busy(): boolean {
    return this.sending;
  }

  /** A message can be sent now: the tab writes and nothing runs. */
  get canSend(): boolean {
    return this.writer && !this.sending && !this.waiting && !this.commanding && !(this.turn && (this.turn.status === "running" || this.turn.status === "waiting_interaction"));
  }

  /** The turn waits for the user's answer to a request. */
  get waiting(): boolean {
    return this.turn?.status === "waiting_interaction";
  }

  /** Stop applies: a loop drives the turn, or the turn waits for the user. */
  get canStop(): boolean {
    return this.sending || this.waiting;
  }

  get currentModel(): CatalogEntry | undefined {
    return this.models.find((m) => m.id === this.workspace?.model_id);
  }

  // ---- Start -----------------------------------------------------------

  async start() {
    watchTheme((theme) => this.host.theme(theme));
    // The shell comes while the server prepares the workspace.
    const giveUp = new AbortController();
    const shell = warm(
      SHELL_URL,
      (bytes) => {
        this.loading.shellBytes = bytes;
        this.emit();
      },
      giveUp.signal,
    ).then((whole) => {
      // The Worker starts over after a failure, and does not count.
      if (!whole) this.loading.shellBytes = 0;
      this.loading.shellReady = whole;
      this.emit();
    });
    try {
      const session = await this.api.session(this.holder);
      this.workspace = session.workspace;
      this.models = session.models ?? [];
      this.objects = session.objects ?? this.objects;
      this.sharing = session.sharing ?? this.sharing;
      this.tools = session.tools ?? [];
      this.sandbox = session.sandbox ?? {};
      this.messages = session.messages ?? [];
      this.marks = session.marks ?? [];
      this.serverCommands = session.commands ?? [];
      this.starters = session.starters ?? [];
      this.turn = session.turn;
      this.extensions = session.extensions ?? [];
      this.interactions = session.interactions ?? [];
      if (typeof window !== "undefined") this.#detachHost = this.host.attach(window);
      this.emit();

      const lease = await this.api.lease(this.holder);

      this.loading.step = "files";
      this.emit();
      const reads = session.state?.reads ?? {};
      const snapshot = await manifestToSnapshot(session.manifest ?? {}, session.state?.cwd ?? HOME, (sha) => this.api.getBlob(sha), (done, total) => {
        this.loading.files = { done, total };
        this.emit();
      });

      this.loading.step = "shell";
      this.emit();
      await shell;
      const loaded = loadShellModules(session.shell_modules);
      this.#worker = await HardnessWorker.start({
        wasmURL: SHELL_URL,
        workerURL,
        snapshot,
        config: this.sandbox,
        // The server tools allowed in the shell are commands the server
        // runs: the shell of the Worker asks it, with the token of the
        // session, and waits no longer than a script may last.
        remoteCommands: session.shell_commands?.length
          ? { url: `/api/workspaces/${encodeURIComponent(this.config.workspace)}/shell-calls`, timeout: this.sandbox.timeout_ms || 10000, token: this.config.csrf }
          : null,
        // A name of the catalogue is never one of the tools: the server
        // refuses it.
        modules: { ...shellTools(session.shell_tools), ...loaded.modules },
        onChanges: () => this.emit(),
      });

      const worker = this.#worker;
      this.publisher = new Publisher(
        this.api,
        {
          snapshot: () => worker.snapshot() as ShellSnapshot,
          agentState: () => ({ reads: this.shell.reads, cwd: this.shell.cwd }),
        },
        { manifest: session.manifest ?? {}, revision: session.workspace.revision, epoch: lease.epoch, writer: lease.writer },
      );
      this.publisher.rememberAgentState(reads, session.state?.cwd ?? "");
      this.publisher.subscribe(() => {
        this.#watchCommands();
        this.emit();
      });
      this.#commandFiles = commandFiles(this.publisher.manifest);

      this.shell = new Shell(worker as any, this.publisher, reads, snapshot.cwd, loaded.bases);
      this.shell.subscribe(() => this.emit());
      // The files came in as a restore: no mutation. The reads come back
      // from the saved state (CTX-03).
      await this.shell.loadReads(reads);

      this.#runner = new TurnRunner(
        {
          api: this.api,
          shell: this.shell,
          publisher: this.publisher,
          runLocal: (name, args) => runLocalTool(this.shell, name, args),
          holder: this.holder,
          runExtension: (call, signal) => this.#runExtensionTool(call, signal),
          beforeStep: compactor(this.extensions)
            ? async (turnID) => {
                await compactWithExtension(this.api, this.host, this.extensions, turnID);
              }
            : undefined,
          tool: (name) => this.tools.find((t) => t.spec.name === name),
          confirm: (request) => this.#confirm(request),
        },
        {
          message: (message) => this.#upsertMessage(message),
          draft: (text) => {
            this.draft = text;
            this.emit();
          },
          activity: (activity) => {
            this.activity = activity;
            this.emit();
          },
          rewound: (fromSeq) => this.#rewound(fromSeq),
          turn: (turn) => {
            this.turn = turn;
            this.emit();
          },
          running: (callID) => {
            this.runningCall = callID;
            this.emit();
          },
          interaction: (interaction) => this.#upsertInteraction(interaction),
          files: (call, files) => this.#offer(call, files),
        },
      );
      // A turn that waits for the user is still open after a reload: the
      // answer resumes it from this tab.
      this.#runner.adopt(session.turn);

      const waiting = session.mcp_connections ?? [];
      if (waiting.length) {
        const names = waiting.map((c) => `« ${c.label} »`).join(", ");
        this.notice = {
          kind: "info",
          text:
            waiting.length === 1
              ? `Les outils du serveur ${names} attendent votre connexion personnelle.`
              : `Les outils des serveurs ${names} attendent votre connexion personnelle.`,
          link: { href: "/connections", label: "Mes connexions" },
        };
      }

      this.#renewal = setInterval(() => void this.#renewLease(), LEASE_RENEWAL_MS);
      window.addEventListener("beforeunload", this.#beforeUnload);
      this.phase = "ready";
      // What changed in the folder while the workspace was closed comes
      // back first. A turn whose step went on without a page goes on here,
      // and the folder waits for its end.
      if (lease.writer && this.turn?.status === "running") void this.#resume();
      if (lease.writer && this.workspace.synced) void this.syncFolder();
    } catch (err) {
      giveUp.abort();
      console.error(err);
      this.phase = "failed";
      this.loadError = err instanceof Error ? err.message : "Le workspace n'a pas pu s'ouvrir.";
    }
    this.emit();
  }

  /** Stops the timers and the shell, when the page goes away. */
  dispose() {
    this.#detachHost?.();
    if (this.#renewal) clearInterval(this.#renewal);
    this.#renewal = null;
    this.#worker?.terminate();
  }

  #beforeUnload = (event: BeforeUnloadEvent) => {
    const state = this.publisher?.state.kind;
    if (state === "saving" || state === "unsaved" || this.sending) {
      event.preventDefault();
    }
  };

  async #renewLease() {
    if (!this.publisher || !this.publisher.writer) return;
    try {
      const lease = await this.api.lease(this.holder);
      if (!lease.writer) {
        this.publisher.readOnly("Un autre onglet a repris l'écriture de ce workspace. Celui-ci est en lecture seule.");
        this.emit();
      }
    } catch {
      // A missed renewal is retried at the next tick.
    }
  }

  /** Takes the write lease back in this tab, then reloads to start from what is published. */
  async takeOver() {
    try {
      await this.api.lease(this.holder, true);
      window.location.reload();
    } catch (err) {
      this.#show(err);
    }
  }

  // ---- Conversation ----------------------------------------------------

  #upsertMessage(message: Message) {
    const index = this.messages.findIndex((m) => m.id === message.id);
    if (index >= 0) this.messages = [...this.messages.slice(0, index), message, ...this.messages.slice(index + 1)];
    else this.messages = [...this.messages, message];
    this.emit();
  }

  /**
   * Sends a message and runs the turn it opens. False when it was refused.
   * A command is sent as typed, "/name arguments": the server expands it.
   */
  async send(content: string, command = false, notice: Notice | null = null, rewind = 0): Promise<boolean> {
    if (!this.#runner || this.sending || !content.trim()) return false;
    this.sending = true;
    // A command that sends a text may also say something: it stays.
    this.notice = notice;
    this.emit();
    const before = this.messages.length;
    let rewound = false;
    this.#onRewound = () => {
      rewound = true;
    };
    try {
      await this.#runner.send(content, command, rewind);
    } catch (err) {
      this.#show(err);
      if (this.turn && this.turn.status === "running" && err instanceof ApiError) {
        // The server failed the turn, or will close it when it is reopened.
        this.turn = { ...this.turn, status: "failed", error: err.message };
      }
    } finally {
      this.sending = false;
      this.emit();
    }
    this.#onRewound = null;
    // Accepted when the server recorded the message.
    return rewound || this.messages.length > before;
  }

  #onRewound: (() => void) | null = null;

  /**
   * Sends again an edited message of the user: the server removes it and
   * all that followed, then starts a turn with the new text. A command is
   * sent as such when the server expands it; the others are refused.
   */
  async resend(seq: number, text: string): Promise<boolean> {
    if (!this.canSend) return false;
    const invocation = parseCommand(text);
    if (invocation) {
      const command = this.commands.find((entry) => entry.name === invocation.name);
      // An unknown name goes to the server, which says it is unknown.
      const expanded = !command || command.source === "workspace" || command.source === "definition" || (command.source === "plugin" && command.sends);
      if (!expanded) {
        this.notice = { kind: "warn", text: "Un message modifié ne peut pas être une commande qui s'exécute dans l'onglet. Envoyez-la depuis la saisie." };
        this.emit();
        return false;
      }
      return this.send(text.trim(), true, null, seq);
    }
    return this.send(unescapeSlash(text), false, null, seq);
  }

  /** What the conversation keeps of itself after it was cut before fromSeq. */
  async #rewound(fromSeq: number) {
    this.messages = this.messages.filter((m) => m.seq < fromSeq);
    this.marks = this.marks.filter((mark) => mark.after_seq < fromSeq);
    const turns = new Set(this.messages.map((m) => m.turn_id));
    this.interactions = this.interactions.filter((i) => turns.has(i.turn_id));
    // The server cut the conversation: the edit is done, whatever follows.
    this.#onRewound?.();
    this.emit();
    // A reset that was removed no longer lifts a restriction.
    void this.refreshObjects();
    // The agent forgets what it read in what was removed. The server did
    // so already; a tab that fails here learns it at its next load.
    try {
      await this.shell.loadReads({});
      this.publisher.rememberAgentState({}, this.shell.cwd);
    } catch {
      this.notice = { kind: "warn", text: "La conversation repart de votre message, mais l'onglet n'a pas pu oublier les lectures de l'agent : rechargez la page avant qu'il n'écrive." };
      this.emit();
    }
  }

  #commandFiles = "";
  #commandsAsked = 0;
  #commandsAt = 0;

  /** Lists the commands again when a file commands/<name>.md changed. */
  #watchCommands() {
    const files = commandFiles(this.publisher.manifest);
    if (files === this.#commandFiles) return;
    this.#commandFiles = files;
    this.refreshCommands(true);
  }

  /**
   * Asks the server for its commands again: those of the directory of
   * definitions change without this tab knowing. Not more than every 30 s
   * unless forced. Only the answer to the last request counts.
   */
  refreshCommands(force = false) {
    const now = Date.now();
    if (!force && now - this.#commandsAt < 30_000) return;
    this.#commandsAt = now;
    const asked = ++this.#commandsAsked;
    this.api.commands().then(
      (commands) => {
        if (asked !== this.#commandsAsked) return;
        this.serverCommands = commands;
        this.emit();
      },
      () => {},
    );
  }

  /** The commands of the conversation: the built-in ones first. */
  get commands(): ChatCommand[] {
    return mergeCommands(BUILTIN, this.serverCommands, extensionCommands(this.extensions));
  }

  /**
   * Runs a command of the conversation. True when it ran: the composer
   * then forgets what was typed.
   */
  async runChatCommand(invocation: Invocation): Promise<boolean> {
    const command = this.commands.find((c) => c.name === invocation.name);
    if (!command) {
      this.notice = { kind: "warn", text: `Commande inconnue : /${invocation.name}. /help liste les commandes ; commencez par « // » pour envoyer le texte tel quel.` };
      this.emit();
      return false;
    }
    if (command.source === "workspace" || command.source === "definition" || (command.source === "plugin" && command.sends)) {
      // A turn like a message: the server expands it and says so.
      return this.send(`/${invocation.name}${invocation.args ? " " + invocation.args : ""}`, true);
    }
    if (command.name === "help") {
      this.notice = { kind: "info", text: "Les commandes de la conversation :", commands: this.commands };
      this.emit();
      return true;
    }
    if (!this.writer || this.sending || this.waiting || this.commanding) {
      this.notice = { kind: "warn", text: "Une commande attend la fin du tour en cours, dans l'onglet qui écrit." };
      this.emit();
      return false;
    }
    this.commanding = true;
    this.notice = null;
    this.emit();
    let prompt = "";
    try {
      if (command.source === "plugin") {
        this.notice = { kind: "info", text: await this.api.runCommand(command.name, invocation.args) };
        return true;
      }
      if (command.source === "extension") {
        const extension = this.extensions.find((e) => e.id === command.owner);
        if (!extension) return false;
        const result = (await this.host.call(extension, "command", { name: command.name, args: invocation.args })) as { notice?: unknown; prompt?: unknown } | null;
        if (result && typeof result.notice === "string" && result.notice) this.notice = { kind: "info", text: result.notice };
        if (result && typeof result.prompt === "string") prompt = result.prompt.trim();
        return true;
      }
      switch (command.name) {
        case "reset": {
          const mark = await this.api.reset();
          // The server forgot what the agent read: the shell does too.
          await this.shell.loadReads({});
          this.publisher.rememberAgentState({}, this.shell.cwd);
          this.marks = [...this.marks, mark];
          // What the agent read narrows the models no longer.
          await this.refreshObjects();
          this.notice = { kind: "ok", text: "L'agent repart de zéro. La conversation reste affichée, il ne la voit plus." };
          return true;
        }
        case "compact": {
          const mark = await this.api.compact();
          this.marks = [...this.marks, mark];
          this.notice = { kind: "ok", text: "La conversation est résumée : l'agent en voit le résumé." };
          return true;
        }
        default:
          return false;
      }
    } catch (err) {
      if (command.source === "extension") {
        this.notice = { kind: "danger", text: `/${command.name} : ${err instanceof Error ? err.message : "la commande a échoué."}` };
      } else this.#show(err);
      return false;
    } finally {
      this.commanding = false;
      this.emit();
      // What an extension asks to send goes as the user's message.
      if (prompt) void this.send(prompt, false, this.notice);
    }
  }

  /** Drives again a turn that runs after an answer, in this tab. */
  async #resume() {
    if (!this.#runner || this.sending || this.#runner.looping) return;
    this.sending = true;
    this.emit();
    try {
      await this.#runner.resume(this.messages);
    } catch (err) {
      this.#show(err);
      if (this.turn && this.turn.status === "running" && err instanceof ApiError && err.code !== "waiting_interaction") {
        this.turn = { ...this.turn, status: "failed", error: err.message };
      }
    } finally {
      this.sending = false;
      this.emit();
    }
  }

  // ---- Interactions (EXT-04) -------------------------------------------

  #upsertInteraction(interaction: Interaction) {
    const index = this.interactions.findIndex((i) => i.id === interaction.id);
    this.interactions =
      index >= 0 ? [...this.interactions.slice(0, index), interaction, ...this.interactions.slice(index + 1)] : [...this.interactions, interaction];
    this.emit();
  }

  /** The request a call showed, if any. */
  interactionFor(turnID: string, callID: string): Interaction | undefined {
    return this.interactions.find((i) => i.turn_id === turnID && i.call_id === callID);
  }

  extension(id: string): ExtensionInfo | undefined {
    return this.extensions.find((e) => e.id === id);
  }

  #closed(outcome: InteractionOutcome) {
    this.#upsertInteraction(outcome.interaction);
    this.#upsertMessage(outcome.message);
    delete this.interactionErrors[outcome.interaction.id];
    this.turn = outcome.turn;
    this.#runner?.adopt(outcome.turn);
    this.emit();
    // The turn runs again: this tab drives it. A loop still finishing the
    // other calls of the same answer picks it up by itself.
    if (outcome.turn.status === "running") void this.#resume();
  }

  /**
   * Sends the answer to a request. A refused answer (422) is kept next to
   * the request and thrown: the turn does not resume.
   */
  async answerInteraction(id: string, response: unknown): Promise<void> {
    await this.#closeInteraction(id, () => this.api.answerInteraction(id, this.holder, response));
  }

  async cancelInteraction(id: string): Promise<void> {
    await this.#closeInteraction(id, () => this.api.cancelInteraction(id, this.holder));
  }

  async #closeInteraction(id: string, send: () => Promise<InteractionOutcome>) {
    if (this.interactionBusy[id]) throw new ApiError(409, { code: "busy", message: "Une réponse est déjà en cours d'envoi." });
    this.interactionBusy = { ...this.interactionBusy, [id]: true };
    this.emit();
    try {
      this.#closed(await send());
    } catch (err) {
      const message = err instanceof ApiError ? err.message : "La réponse n'a pas pu être envoyée.";
      this.interactionErrors = { ...this.interactionErrors, [id]: message };
      if (err instanceof ApiError && err.code === "interaction_closed") void this.#refreshInteractions();
      throw err;
    } finally {
      const { [id]: _, ...rest } = this.interactionBusy;
      this.interactionBusy = rest;
      this.emit();
    }
  }

  /** Reads the requests again, after another tab closed one. */
  async #refreshInteractions() {
    try {
      const session = await this.api.session(this.holder);
      this.interactions = session.interactions ?? [];
      this.emit();
    } catch {
      // The state shown stays as it was.
    }
  }

  // ---- Extensions ------------------------------------------------------

  /** The signal of the extension tool that runs, for the renderings it asks for. */
  #toolSignal: AbortSignal | null = null;

  /**
   * Records a file an extension wrote as bytes as read by the agent: the
   * tool tells the agent its path, and the agent could not read a picture
   * or a PDF as text anyway. A later rendering may then replace it, even
   * after a reload, when the guard no longer knows the extension wrote it.
   */
  async #knownToAgent(path: string) {
    try {
      await this.shell.run({ op: "read_bytes", path: toShell(path) }, "agent");
    } catch {
      // The file was written: only the right to replace it is missing.
    }
  }

  async #runExtensionTool(call: ToolCall, signal: AbortSignal): Promise<ToolOutcome> {
    const extension = call.extension ? this.extension(call.extension) : undefined;
    if (!extension) return { content: `error: the extension that provides "${call.name}" is not available in this tab`, status: "error" };
    let args: unknown;
    try {
      args = JSON.parse(call.arguments || "{}");
    } catch {
      return { content: "error: the tool arguments must be a JSON object", status: "error" };
    }
    const name = call.name.startsWith(`${extension.id}_`) ? call.name.slice(extension.id.length + 1) : call.name;
    try {
      this.#toolSignal = signal;
      try {
        return toolContent(await this.host.call(extension, "tool", { name, arguments: args }, { signal }));
      } finally {
        this.#toolSignal = null;
      }
    } catch (err) {
      if (err instanceof DOMException && err.name === "AbortError") throw err;
      return { content: `error: ${err instanceof Error ? err.message : String(err)}`, status: "error" };
    }
  }

  /** Runs an action of the action bar, or an entry of the menu. */
  async runContribution(ref: PanelRef, kind: "action" | "menu") {
    try {
      const result = (await this.host.call(ref.extension, kind, { id: ref.panel.id })) as { notice?: unknown } | null;
      if (result && typeof result.notice === "string" && result.notice) this.notice = { kind: "info", text: result.notice };
    } catch (err) {
      this.notice = { kind: "danger", text: `${ref.extension.name} : ${err instanceof Error ? err.message : "l'action a échoué."}` };
    }
    this.emit();
  }

  /** True when the extension may render requests. */
  rendersInteractions(extension: ExtensionInfo | undefined): boolean {
    return has(extension, "interactions");
  }

  // ---- Server actions (SRV-04, SRV-06) ---------------------------------

  #confirm(request: ConfirmRequest): Promise<Confirmation> {
    const id = request.call.id;
    return new Promise<Confirmation>((resolve, reject) => {
      const clear = () => {
        this.#confirmWaiters.delete(id);
        const { [id]: _, ...rest } = this.confirmations;
        this.confirmations = rest;
        this.emit();
      };
      if (request.signal.aborted) {
        reject(new DOMException("aborted", "AbortError"));
        return;
      }
      request.signal.addEventListener(
        "abort",
        () => {
          clear();
          reject(new DOMException("aborted", "AbortError"));
        },
        { once: true },
      );
      this.#confirmWaiters.set(id, {
        resolve: (decision) => {
          clear();
          resolve(decision);
        },
        reject,
      });
      this.confirmations = { ...this.confirmations, [id]: { call: request.call, tool: request.tool, retry: request.retry } };
      this.emit();
    });
  }

  /** The user's decision about a server action. */
  decide(callID: string, decision: Confirmation) {
    this.#confirmWaiters.get(callID)?.resolve(decision);
  }

  #offer(call: ToolCall, files: ProducedFile[]) {
    const turnID = this.turn?.id ?? "";
    this.offered = [
      ...this.offered,
      ...files.map((file, index) => ({ key: `${turnID}/${call.id}/${index}`, callID: call.id, turnID, file })),
    ];
    this.emit();
  }

  /** Where an offered file goes by default: its name, in the current directory. */
  defaultPath(file: ProducedFile): string {
    const name = file.name.replace(/^.*[\\/]/, "") || "fichier";
    const dir = this.shell ? toWorkspace(this.shell.cwd) : null;
    return dir ? `${dir}/${name}` : name;
  }

  #updateOffered(key: string, patch: Partial<OfferedFile>) {
    this.offered = this.offered.map((o) => (o.key === key ? { ...o, ...patch } : o));
    this.emit();
  }

  /**
   * Saves an offered file in the workspace, as a plugin: a new file is
   * created; an existing one is replaced only if the agent read its current
   * version (AC-06). The bytes go through the guard of the module.
   */
  async saveOffered(key: string, path: string): Promise<boolean> {
    const offered = this.offered.find((o) => o.key === key);
    if (!offered) return false;
    if (!this.writer) {
      this.#updateOffered(key, { error: "Ce workspace est en lecture seule dans cet onglet." });
      return false;
    }
    this.#updateOffered(key, { busy: true, error: undefined });
    const outcome = await saveProducedFile(this.shell, path, offered.file.data);
    if (!outcome.ok) {
      this.#updateOffered(key, { busy: false, error: outcome.message });
      return false;
    }
    void this.publisher.publish("agent");
    this.#updateOffered(key, { busy: false, savedAt: path });
    return true;
  }

  /** The bytes of an offered file, for a download. */
  offeredBytes(key: string): Uint8Array | null {
    const offered = this.offered.find((o) => o.key === key);
    return offered ? decodeBase64(offered.file.data) : null;
  }

  async stop() {
    if (!this.#runner || this.stopping || !this.canStop) return;
    this.stopping = true;
    this.emit();
    const turnID = this.turn?.id;
    try {
      const outcome = await this.#runner.stop();
      // The server closed what the turn awaited.
      this.interactions = this.interactions.map((i) => (i.turn_id === turnID && i.status === "pending" ? { ...i, status: "cancelled" } : i));
      this.notice = outcome.alreadySaved
        ? { kind: "info", text: "Tour arrêté. Les changements précédant l'arrêt étaient déjà enregistrés." }
        : outcome.interrupted
          ? { kind: "info", text: "Tour arrêté. Le script en cours a été interrompu et ce qu'il avait écrit n'a pas été gardé." }
          : { kind: "info", text: "Tour arrêté." };
    } catch (err) {
      this.#show(err);
    } finally {
      this.stopping = false;
      this.emit();
    }
  }

  async selectModel(modelID: string) {
    const previous = this.workspace.model_id;
    this.workspace = { ...this.workspace, model_id: modelID };
    this.emit();
    try {
      this.workspace = await this.api.patchWorkspace({ model_id: modelID });
      if (this.notice?.pickModel) this.notice = null;
    } catch (err) {
      this.workspace = { ...this.workspace, model_id: previous };
      this.#show(err);
    }
    this.emit();
  }

  /** Reads again what the agent may use, and the models that leaves. */
  async refreshObjects() {
    try {
      this.#applyObjects(await this.api.objects());
    } catch (err) {
      // What is shown may be old: the server checks every choice anyway.
      console.warn("could not refresh the objects of the workspace", err);
    }
    this.emit();
  }

  #applyObjects(state: ObjectsState) {
    this.workspace = state.workspace;
    this.objects = state.objects;
    this.models = state.models;
  }

  /** Gives an object to the agent, or takes it back. The model may follow. */
  async chooseObject(id: string, used: boolean) {
    if (this.choosing) return;
    this.choosing = true;
    this.emit();
    const before = this.workspace.model_id;
    try {
      this.#applyObjects(await this.api.chooseObject(id, used));
      if (this.notice?.pickModel) this.notice = null;
      if (this.workspace.model_id !== before) {
        const object = this.objects.kinds.flatMap((kind) => kind.objects).find((o) => o.id === id);
        this.notice = modelNotice(this.currentModel?.label, this.models.length, used && object?.restricted ? object.name : "");
      }
    } catch (err) {
      this.#show(err);
    } finally {
      this.choosing = false;
      this.emit();
    }
  }

  /** Turns an error into a notice the user can act on. */
  #show(err: unknown) {
    if (!(err instanceof ApiError)) {
      console.error(err);
      this.notice = { kind: "danger", text: "Une erreur inattendue est survenue. Rechargez la page." };
      this.emit();
      return;
    }
    switch (err.code) {
      case "model_not_allowed":
        // The rights, or the models of a collection, changed since.
        void this.refreshObjects();
        this.notice = { kind: "warn", text: err.message, pickModel: true };
        break;
      case "model_required":
        this.notice = { kind: "warn", text: err.message, pickModel: true };
        break;
      case "reauth_required": {
        const provider = encodeURIComponent(err.body.provider_id ?? "");
        const next = encodeURIComponent(`/w/${this.config.workspace}`);
        this.notice = { kind: "warn", text: err.message, link: { href: `/llm/${provider}/link?next=${next}`, label: "Relier mon compte" } };
        break;
      }
      case "lease_lost":
        this.publisher?.readOnly(err.message);
        this.notice = { kind: "warn", text: err.message };
        break;
      case "unauthenticated":
        break;
      default:
        this.notice = { kind: "danger", text: err.message };
    }
    this.emit();
  }

  /** The user has yet to do this first step. */
  stepLeft(step: "tour" | "file"): boolean {
    return this.#stepsLeft.has(step);
  }

  /** Tells the server a first step is done, once. */
  stepDone(step: "tour" | "file") {
    if (!this.#stepsLeft.delete(step)) return;
    // Lost, it comes back at the next page: nothing to say to the user.
    this.api.onboardingStep(step).catch((err) => console.warn("could not record a first step", err));
  }

  /** Puts a suggested message in the field, for the user to send. */
  suggestMessage(text: string) {
    this.prefill = { text, n: (this.prefill?.n ?? 0) + 1 };
    this.emit();
  }

  dismissNotice() {
    this.notice = null;
    this.emit();
  }

  retrySave() {
    void this.publisher.publish("human");
  }

  // ---- Folder ----------------------------------------------------------

  /**
   * Brings back what changed in the folder of the workspace, on its
   * location, and publishes it. The changes of the tab are published
   * first, so the server compares the folder with them. confirmRemovals
   * lets a mass removal through.
   */
  async syncFolder(confirmRemovals = false) {
    if (!this.workspace?.synced || !this.writer || this.syncing) return;
    if (this.busy || this.turn?.status === "running") {
      this.#syncAsked = true;
      this.notice = { kind: "info", text: "La synchronisation partira à la fin de la réponse en cours." };
      this.emit();
      return;
    }
    this.syncing = true;
    this.emit();
    try {
      if (!(await this.publisher.publish("human"))) return;
      const result = await this.api.syncFolder(this.holder, this.publisher.epoch, confirmRemovals);
      if (result.removals) {
        this.notice = {
          kind: "warn",
          text: `${result.removals === 1 ? "Un fichier a" : `${result.removals} des ${result.files} fichiers ont`} disparu du dossier « ${this.workspace.folder} ». Rien n'a été supprimé ici pour l'instant.`,
          confirmRemovals: result.removals,
        };
        return;
      }
      const failed: string[] = [];
      const present = new Set(this.files().map((row) => row.path));
      for (const change of result.changes) {
        const path = toShell(change.path);
        if (change.removed) {
          // A file already gone is what was asked; another failure is
          // named, and the next synchronisation hands it again.
          if (present.has(change.path)) await this.shell.run({ op: "remove", path, recursive: false }, "sync").catch(() => failed.push(change.path));
          continue;
        }
        const bytes = await this.api.getBlob(change.sha256!);
        // A directory the folder replaced with this file, emptied by the
        // removals above, gives way; one that still holds something stays,
        // and the write fails.
        // Only empty directories under it, at any depth: they go with it.
        if (present.has(change.path)) {
          const entries = this.shell.snapshot().entries;
          const isDir = entries.some((entry) => entry.is_dir && toWorkspace(entry.path) === change.path);
          const holds = entries.some((entry) => !entry.is_dir && (toWorkspace(entry.path) ?? "").startsWith(`${change.path}/`));
          if (isDir && !holds) await this.shell.run({ op: "remove", path, recursive: true }, "sync");
        }
        // A write that fails is named, as a removal is, and the others go
        // on: the next synchronisation hands it again.
        await this.shell.run({ op: "write_bytes", path, data: encodeBase64(bytes) }, "sync").catch(() => failed.push(change.path));
      }
      if (result.changes.length && !(await this.publisher.publish("human"))) return;
      const notice = syncNotice(result, this.workspace.folder ?? "", failed);
      if (notice) this.notice = notice;
      else if (this.notice?.confirmRemovals) this.notice = null;
    } catch (err) {
      this.#show(err);
    } finally {
      this.syncing = false;
      this.emit();
    }
  }

  // ---- Files -----------------------------------------------------------

  files(): FileRow[] {
    if (!this.shell) return [];
    const pending = this.publisher.pendingMutations;
    const save = this.publisher.state;
    const upload = save.kind === "saving" ? save.upload : undefined;
    const rows: FileRow[] = [];
    for (const entry of this.shell.snapshot().entries) {
      const path = toWorkspace(entry.path);
      if (path === null) continue;
      const data = entry.data ?? "";
      const size = entry.is_dir ? 0 : Math.floor((data.length * 3) / 4) - (data.endsWith("==") ? 2 : data.endsWith("=") ? 1 : 0);
      rows.push({
        path,
        name: path.slice(path.lastIndexOf("/") + 1),
        depth: path.split("/").length - 1,
        dir: !!entry.is_dir,
        size,
        unsaved: [...pending.keys()].some((p) => p === entry.path || p.startsWith(entry.path + "/")),
        uploading: upload?.path === path ? uploadPercent(upload) : undefined,
      });
    }
    return rows.sort((a, b) => (a.path < b.path ? -1 : a.path > b.path ? 1 : 0));
  }

  /** Runs a request as the user, then publishes. Throws the module's error. */
  async #human(request: Record<string, unknown>): Promise<any> {
    if (!this.writer) throw new Error("Ce workspace est en lecture seule dans cet onglet.");
    const response = await this.shell.run(request, "human");
    void this.publisher.publish("human");
    return response;
  }

  async readText(path: string): Promise<string> {
    const response = await this.shell.run({ op: "read_file", path: toShell(path) }, "human");
    return response.content ?? "";
  }

  /**
   * What tells a viewer that the file it shows changed: the content of the
   * file in the shell, and the last published revision.
   */
  fileVersion(path: string): { data: string; revision: number } {
    const shellPath = toShell(path);
    const entry = this.shell?.snapshot().entries.find((e) => e.path === shellPath);
    return { data: entry?.data ?? "", revision: this.publisher?.revision ?? 0 };
  }

  async readBytes(path: string): Promise<Uint8Array> {
    const response = await this.shell.run({ op: "read_bytes", path: toShell(path) }, "human");
    const binary = atob(response.data ?? "");
    const bytes = new Uint8Array(binary.length);
    for (let i = 0; i < binary.length; i++) bytes[i] = binary.charCodeAt(i);
    return bytes;
  }

  async writeText(path: string, content: string) {
    await this.#human({ op: "write_file", path: toShell(path), content });
  }

  async makeDir(path: string) {
    await this.#human({ op: "mkdir", path: toShell(path) });
  }

  async remove(path: string) {
    await this.#human({ op: "remove", path: toShell(path), recursive: true });
  }

  async rename(from: string, to: string) {
    const quote = (s: string) => `'${s.replace(/'/g, `'\\''`)}'`;
    const response = await this.#human({ op: "exec", script: `mv -- ${quote(toShell(from))} ${quote(toShell(to))}` });
    const result = response.result as ExecResult;
    if (result.exit_code !== 0) throw new Error(result.stderr.trim() || `mv a échoué (code ${result.exit_code})`);
  }

  /** Puts an uploaded file in the workspace, as the user. */
  async upload(path: string, bytes: Uint8Array) {
    if (!this.writer) throw new Error("Ce workspace est en lecture seule dans cet onglet.");
    let text: string | null = null;
    try {
      text = new TextDecoder("utf-8", { fatal: true }).decode(bytes);
    } catch {
      text = null;
    }
    if (text !== null) {
      await this.writeText(path, text);
      return;
    }
    // write_file only takes text. Binary content goes in through a restore
    // of the files with it added, attributed to the user.
    const shellPath = toShell(path);
    const current = this.shell.snapshot();
    const entries = current.entries.filter((e) => e.path !== shellPath);
    const parents: string[] = [];
    for (let i = shellPath.indexOf("/", HOME.length + 1); i > 0; i = shellPath.indexOf("/", i + 1)) parents.push(shellPath.slice(0, i));
    for (const parent of parents) {
      if (!entries.some((e) => e.path === parent)) entries.push({ path: parent, is_dir: true });
    }
    entries.push({ path: shellPath, data: encodeBase64(bytes), mode: 0o644 });
    entries.sort((a, b) => (a.path < b.path ? -1 : a.path > b.path ? 1 : 0));
    await this.shell.restoreWith({ cwd: this.shell.cwd, entries }, { [shellPath]: { origin: "human" } });
    void this.publisher.publish("human");
  }

  // ---- Terminal --------------------------------------------------------

  #line(kind: TerminalLine["kind"], text: string) {
    this.terminal = [...this.terminal.slice(-400), { id: ++this.#lineID, kind, text }];
  }

  prompt(): string {
    const cwd = this.shell?.cwd ?? HOME;
    return (cwd === HOME ? "~" : cwd.startsWith(HOME + "/") ? "~" + cwd.slice(HOME.length) : cwd) + " $";
  }

  async runCommand(script: string) {
    if (!script.trim()) return;
    this.#line("command", `${this.prompt()} ${script}`);
    this.terminalBusy = true;
    this.emit();
    try {
      const response = await this.#human({ op: "exec", script });
      const result = response.result as ExecResult;
      if (result.stdout) this.#line("stdout", clip(result.stdout.replace(/\n$/, "")));
      if (result.stderr) this.#line("stderr", clip(result.stderr.replace(/\n$/, "")));
      if (result.exit_code !== 0 || result.timed_out || result.truncated) {
        const parts = [`code de sortie ${result.exit_code}`];
        if (result.timed_out) parts.push("délai dépassé");
        if (result.truncated) parts.push("sortie tronquée");
        this.#line("status", `[${parts.join(" · ")}]`);
      }
    } catch (err) {
      this.#line("stderr", err instanceof Error ? err.message : String(err));
    } finally {
      this.terminalBusy = false;
      this.emit();
    }
  }

  /** Stops the command of the terminal. */
  async interruptCommand() {
    // Only the terminal's own command: the agent's is stopped with the turn.
    if (this.terminalBusy && !this.runningCall) await this.shell.interrupt();
  }

  clearTerminal() {
    this.terminal = [];
    this.emit();
  }
}
