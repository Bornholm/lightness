// The shell of the workspace: one hardness worker that the agent and the
// user share. Every request names its actor. After each completed request,
// the guard of the module is asked what changed (war_take) and what the agent
// has read (war_state): the mutations go to the publisher, the reads are kept
// to bring them back into a module that replaces this one.

import { decodeBase64, type ShellSnapshot } from "./files";
import type { Mutation, Origin } from "./types";

/** The most a restore_write request carries: the 1 MiB of hardness. */
const RESTORE_CHUNK_BYTES = 1 << 20;

/** What the shell needs of a HardnessWorker. */
export interface WorkerLike {
  call(request: Record<string, unknown>): Promise<any>;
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

  /** What the agent had read after the last completed request. */
  reads: Record<string, string>;
  cwd: string;

  constructor(worker: WorkerLike, sink: MutationSink, reads: Record<string, string>, cwd: string) {
    this.#worker = worker;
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
    return this.#running;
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
      await this.#collect();
      if (typeof response?.cwd === "string" && response.cwd) this.cwd = response.cwd;
      this.#changed();
      return response;
    });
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
