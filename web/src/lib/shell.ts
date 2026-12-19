// The shell of the workspace: one hardness worker that the agent and the
// user share. Every request names its actor. After each completed request,
// the guard of the module is asked what changed (war_take) and what the agent
// has read (war_state): the mutations go to the publisher, the reads are kept
// to bring them back into a module that replaces this one.

import { decodeBase64, type ShellSnapshot } from "./files";
import { unloaded, type ModuleBases } from "./modules";
import { HardnessInterrupted } from "../vendor/hardness/hardness.js";
import type { Mutation, Origin } from "./types";

/** The most a restore_write request carries: the 1 MiB of hardness. */
const RESTORE_CHUNK_BYTES = 1 << 20;

/** What the shell needs of a HardnessWorker. */
export interface WorkerLike {
  call(request: Record<string, unknown>): Promise<any>;
  /** Unpacks an archive into the base of the shell, kept across restarts. */
  addBase?(path: string, source: ArrayBuffer): Promise<void>;
  interrupt(): Promise<void>;
  snapshot(): ShellSnapshot;
}

export interface MutationSink {
  addMutations(mutations: Record<string, Mutation> | undefined): void;
}

export class Shell {
  #worker: WorkerLike;
  #sink: MutationSink;
  #queue: Promise<unknown> = Promise.resolve();
  /** True while a request of an actor is in the module. */
  #running = false;
  #listeners = new Set<() => void>();
  #bases: ModuleBases | null;
  /** Stops the bases loading for a request, which interrupt() cuts too. */
  #loading: AbortController | null = null;

  /** What the agent had read after the last completed request. */
  reads: Record<string, string>;
  cwd: string;

  constructor(worker: WorkerLike, sink: MutationSink, reads: Record<string, string>, cwd: string, bases: ModuleBases | null = null) {
    this.#worker = worker;
    this.#bases = bases;
    this.#sink = sink;
    this.reads = { ...reads };
    this.cwd = cwd;
  }

  subscribe(listener: () => void): () => void {
    this.#listeners.add(listener);
    return () => this.#listeners.delete(listener);
  }

  #changed() {
    for (const listener of this.#listeners) listener();
  }

  /** The files as the last completed request left them. */
  snapshot(): ShellSnapshot {
    return this.#worker.snapshot();
  }

  get busy(): boolean {
    return this.#running || this.#loading !== null;
  }

  /** Loads the reads saved with the workspace into the module. */
  async loadReads(reads: Record<string, string>) {
    this.reads = { ...reads };
    await this.#serial(() => this.#worker.call({ op: "war_load", reads: this.reads }));
  }

  /**
   * Sends a request for an actor and resolves to the response. A failed
   * request throws the error of the module.
   */
  run(request: Record<string, unknown>, actor: Origin): Promise<any> {
    return this.#serial(async () => {
      const exec = request.op === "exec" && typeof request.script === "string";
      // The files a module reads come in before the first script that
      // names it. One that cannot come stops the script before it runs,
      // and so does interrupt().
      if (exec && this.#bases) {
        try {
          await this.#withLoading((signal) => this.#bases!.prepare(request.script as string, this.#addBase, signal));
        } catch (err) {
          this.#changed();
          if (err instanceof Error && err.name === "AbortError") throw new HardnessInterrupted("the script was stopped while the files of its modules were loading");
          throw err;
        }
      }
      this.#running = true;
      let response: any;
      try {
        response = await this.#worker.call({ ...request, actor });
      } catch (err) {
        this.#running = false;
        // A crashed or interrupted module was replaced from the last
        // complete state. Whatever this request did is gone, and so are the
        // reads: they come back from what the last complete request left.
        // After a plain failure, loading them again changes nothing.
        await this.#worker.call({ op: "war_load", reads: this.reads }).catch(() => {});
        this.#changed();
        throw err;
      }
      this.#running = false;
      if (exec) await this.#lateBases(response);
      await this.#collect();
      if (typeof response?.cwd === "string" && response.cwd) this.cwd = response.cwd;
      this.#changed();
      return response;
    });
  }

  #addBase = (path: string, source: ArrayBuffer) => {
    if (!this.#worker.addBase) throw new Error("this shell takes no base");
    return this.#worker.addBase(path, source);
  };

  /**
   * A script that builds the name of a module runs it without its base,
   * which the script did not name: the base comes in for the next ones, and
   * the script says so on its standard error.
   */
  async #lateBases(response: any) {
    const waiting = this.#bases?.waiting ?? [];
    const commands: { args?: string[] }[] = response?.result?.commands ?? [];
    const late = waiting.filter((name) => commands.some((c) => c.args?.[0] === name));
    if (!late.length) return;
    let note: string;
    try {
      const failed = await this.#withLoading((signal) => this.#bases!.load(late, this.#addBase, signal));
      note = failed.length
        ? `${unloaded(failed)} : le script suivant qui le nomme essaiera de nouveau.`
        : `Ce script construit le nom de ${late.join(", ")}, qui a tourné sans ses fichiers : ils sont chargés pour les scripts suivants.`;
    } catch {
      note = `Ce script construit le nom de ${late.join(", ")}, qui a tourné sans ses fichiers : le chargement a été arrêté, le script suivant qui le nomme essaiera de nouveau.`;
    }
    response.result.stderr = (response.result.stderr ?? "") + `lightness: ${note}\n`;
  }

  async #withLoading<T>(fn: (signal: AbortSignal) => Promise<T>): Promise<T> {
    const loading = new AbortController();
    this.#loading = loading;
    try {
      return await fn(loading.signal);
    } finally {
      this.#loading = null;
    }
  }

  /**
   * Gives back to the shell files that a request cannot write, such as
   * binary content: the files are restored as the application, then the
   * changed paths are attributed to actor by hand.
   */
  restoreWith(snapshot: ShellSnapshot, changed: Record<string, Mutation>): Promise<void> {
    return this.#serial(async () => {
      // The content travels beside the JSON, in parts: see restore in hardness.js.
      const contents = new Map<string, Uint8Array>();
      const entries = snapshot.entries.map(({ data, ...entry }) => {
        if (entry.is_dir) return entry;
        const bytes = decodeBase64(data);
        contents.set(entry.path, bytes);
        return { ...entry, size: bytes.length };
      });
      await this.#worker.call({ op: "restore_begin", snapshot: { cwd: snapshot.cwd, entries } });
      for (const [path, bytes] of contents) {
        for (let offset = 0; offset < bytes.length; offset += RESTORE_CHUNK_BYTES) {
          await this.#worker.call({ op: "restore_write", path, offset, payload: bytes.subarray(offset, offset + RESTORE_CHUNK_BYTES) });
        }
      }
      await this.#worker.call({ op: "restore_commit" });
      // A restore removes every file first, which forgets the reads.
      await this.#worker.call({ op: "war_load", reads: this.reads });
      this.#sink.addMutations(changed);
      this.#changed();
    });
  }

  async #collect() {
    const taken = await this.#worker.call({ op: "war_take" });
    this.#sink.addMutations(taken?.mutations);
    const state = await this.#worker.call({ op: "war_state" });
    this.reads = { ...(state?.reads ?? {}) };
  }

  /**
   * Stops the request in progress, if any. The module comes back as the
   * last completed request left it; nothing of the interrupted request
   * remains to be published. Resolves to true when something was stopped.
   */
  async interrupt(): Promise<boolean> {
    // Bases that load for a request stop: the script does not run.
    if (this.#loading) {
      this.#loading.abort();
      return true;
    }
    // Only a request of an actor is cut. The bookkeeping after it is short,
    // and cutting it would lose the mutations of a completed request.
    if (!this.#running) return false;
    await this.#worker.interrupt();
    return true;
  }

  #serial<T>(fn: () => Promise<T>): Promise<T> {
    const result = this.#queue.then(fn);
    this.#queue = result.catch(() => {});
    return result;
  }
}
