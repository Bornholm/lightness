// The state of the workspace page and what the user can do with it. The
// components read it and call its methods; it calls them back on change.

import { HardnessWorker } from "../vendor/hardness/hardness-async.js";
import workerURL from "../vendor/hardness/hardness-worker.js?worker&url";
import { Api, ApiError } from "../lib/api";
import { encodeBase64, HOME, manifestToSnapshot, toShell, toWorkspace, type ShellSnapshot } from "../lib/files";
import { Publisher, type SaveState } from "../lib/publisher";
import { Shell } from "../lib/shell";
import { clip, runLocalTool, type ExecResult } from "../lib/tools";
import { TurnRunner } from "../lib/turn";
import type { CatalogEntry, Message, SandboxConfig, Tool, Turn, Workspace } from "../lib/types";

export interface Notice {
  kind: "info" | "ok" | "warn" | "danger";
  text: string;
  link?: { href: string; label: string };
  /** Points at the model picker. */
  pickModel?: boolean;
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
}

export interface TerminalLine {
  id: number;
  kind: "command" | "stdout" | "stderr" | "status";
  text: string;
}

export interface PageConfig {
  workspace: string;
  csrf: string;
  user: string;
  role: string;
  admin: boolean;
}

const LEASE_RENEWAL_MS = 30_000;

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

export class Controller {
  readonly config: PageConfig;
  readonly api: Api;
  readonly holder: string;

  phase: "loading" | "ready" | "failed" = "loading";
  loadError = "";
  loadStep = "Ouverture du workspace…";

  workspace!: Workspace;
  models: CatalogEntry[] = [];
  tools: Tool[] = [];
  sandbox: SandboxConfig = {};
  messages: Message[] = [];
  turn: Turn | null = null;
  draft: string | null = null;
  runningCall: string | null = null;
  sending = false;
  stopping = false;
  notice: Notice | null = null;
  terminal: TerminalLine[] = [];
  terminalBusy = false;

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
    this.api = new Api(config.workspace, config.csrf);
    this.api.onUnauthenticated = () => {
      window.location.assign("/login");
    };
    this.holder = holderFor(config.workspace);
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

  get currentModel(): CatalogEntry | undefined {
    return this.models.find((m) => m.id === this.workspace?.model_id);
  }

  // ---- Start -----------------------------------------------------------

  async start() {
    try {
      const session = await this.api.session(this.holder);
      this.workspace = session.workspace;
      this.models = session.models ?? [];
      this.tools = session.tools ?? [];
      this.sandbox = session.sandbox ?? {};
      this.messages = session.messages ?? [];
      this.turn = session.turn;
      this.emit();

      const lease = await this.api.lease(this.holder);

      this.loadStep = "Chargement des fichiers…";
      this.emit();
      const reads = session.state?.reads ?? {};
      const snapshot = await manifestToSnapshot(session.manifest ?? {}, session.state?.cwd ?? HOME, (sha) => this.api.getBlob(sha));

      this.loadStep = "Démarrage du shell…";
      this.emit();
      this.#worker = await HardnessWorker.start({
        wasmURL: "/app/lightness.wasm",
        workerURL,
        snapshot,
        config: this.sandbox,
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
      this.publisher.subscribe(() => this.emit());

      this.shell = new Shell(worker as any, this.publisher, reads, snapshot.cwd);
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
        },
        {
          message: (message) => this.#upsertMessage(message),
          draft: (text) => {
            this.draft = text;
            this.emit();
          },
          turn: (turn) => {
            this.turn = turn;
            this.emit();
          },
          running: (callID) => {
            this.runningCall = callID;
            this.emit();
          },
        },
      );

      if (!lease.writer) {
        this.notice = { kind: "warn", text: "Un autre onglet écrit dans ce workspace. Celui-ci est en lecture seule." };
      }

      this.#renewal = setInterval(() => void this.#renewLease(), LEASE_RENEWAL_MS);
      window.addEventListener("beforeunload", this.#beforeUnload);
      this.phase = "ready";
    } catch (err) {
      console.error(err);
      this.phase = "failed";
      this.loadError = err instanceof Error ? err.message : "Le workspace n'a pas pu s'ouvrir.";
    }
    this.emit();
  }

  /** Stops the timers and the shell, when the page goes away. */
  dispose() {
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
        this.notice = { kind: "warn", text: "Un autre onglet a repris l'écriture de ce workspace. Celui-ci est en lecture seule." };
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

  /** Sends a message and runs the turn it opens. False when it was refused. */
  async send(content: string): Promise<boolean> {
    if (!this.#runner || this.sending || !content.trim()) return false;
    this.sending = true;
    this.notice = null;
    this.emit();
    const before = this.messages.length;
    try {
      await this.#runner.send(content);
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
    // Accepted when the server recorded the message.
    const accepted = this.messages.length > before;
    return accepted;
  }

  async stop() {
    if (!this.#runner || this.stopping) return;
    this.stopping = true;
    this.emit();
    try {
      const outcome = await this.#runner.stop();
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

  dismissNotice() {
    this.notice = null;
    this.emit();
  }

  retrySave() {
    void this.publisher.publish("human");
  }

  // ---- Files -----------------------------------------------------------

  files(): FileRow[] {
    if (!this.shell) return [];
    const pending = this.publisher.pendingMutations;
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
