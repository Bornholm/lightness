// A stand-in for HardnessWorker that runs the real lightness.wasm in Node,
// on the calling thread. It keeps the copy of the files the way
// hardness-async.js and hardness-worker.js do: the changes of a call reach
// it when the call completes. A call can be held open, to interrupt it as a
// script would be interrupted while it runs.

import { existsSync, readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { Hardness, HardnessError, HardnessInterrupted } from "../src/vendor/hardness/hardness.js";
import type { ShellSnapshot } from "../src/lib/files";
import type { WorkerLike } from "../src/lib/shell";

export const wasmPath = fileURLToPath(new URL("../../internal/http/dist/lightness.wasm", import.meta.url));
export const haveWasm = existsSync(wasmPath);

interface Held {
  resolve: (value: any) => void;
  reject: (err: unknown) => void;
  deliver: () => void;
}

export class NodeWorker implements WorkerLike {
  #config: object | null;
  #module!: Hardness;
  #entries = new Map<string, any>();
  #dir: string | null = null;
  #generation = 0;
  #syncedDir: string | null = null;
  #held: Held | null = null;
  #ready: Promise<void> = Promise.resolve();
  /** When set, the next call runs in the module but its answer waits. */
  holdNext = false;
  requests: Record<string, unknown>[] = [];

  private constructor(config: object | null) {
    this.#config = config;
  }

  static async start(snapshot: ShellSnapshot | null, config: object | null = null): Promise<NodeWorker> {
    const worker = new NodeWorker(config);
    if (snapshot) {
      worker.#dir = snapshot.cwd;
      for (const entry of snapshot.entries) worker.#entries.set(entry.path, entry);
    }
    await worker.#spawn(snapshot !== null);
    return worker;
  }

  async #spawn(restore: boolean) {
    this.#module = await Hardness.load(readFileSync(wasmPath), { config: this.#config as any });
    if (restore) {
      const restored = this.#module.restore(this.snapshot() as any);
      this.#generation = restored.generation;
      this.#syncedDir = restored.cwd;
    } else {
      this.#generation = 0;
      this.#syncedDir = null;
    }
  }

  snapshot(): ShellSnapshot {
    const entries = [...this.#entries.values()].sort((a, b) => (a.path < b.path ? -1 : a.path > b.path ? 1 : 0));
    return { cwd: this.#dir ?? "", entries };
  }

  #changesSince(response: any) {
    if (response.generation === this.#generation && response.cwd === this.#syncedDir) return undefined;
    let changes: any;
    try {
      changes = this.#module.changes(this.#generation);
    } catch (err) {
      if (this.#module.crashed) throw err;
      return undefined;
    }
    this.#generation = changes.generation;
    this.#syncedDir = changes.cwd;
    return changes;
  }

  #apply(changes: any) {
    for (const removed of changes.removed) {
      for (const path of [...this.#entries.keys()]) {
        if (path === removed || path.startsWith(removed + "/")) this.#entries.delete(path);
      }
    }
    for (const entry of changes.upserts) this.#entries.set(entry.path, entry);
    this.#dir = changes.cwd;
  }

  async call(request: Record<string, unknown>): Promise<any> {
    // As HardnessWorker: a call waits for the module that replaces one.
    await this.#ready;
    this.requests.push(request);
    const response = this.#module.callRaw(request as any);
    const changes = this.#changesSince(response);
    const deliver = () => {
      if (changes) this.#apply(changes);
    };

    if (this.holdNext) {
      this.holdNext = false;
      return await new Promise((resolve, reject) => {
        this.#held = {
          resolve,
          reject,
          deliver: () => {
            deliver();
            if (response.ok) resolve(response);
            else reject(new HardnessError(response.error));
          },
        };
      });
    }

    deliver();
    if (!response.ok) throw new HardnessError(response.error);
    return response;
  }

  /** Lets the held call complete. */
  release() {
    const held = this.#held;
    this.#held = null;
    held?.deliver();
  }

  get holding(): boolean {
    return this.#held !== null;
  }

  async interrupt(): Promise<void> {
    const held = this.#held;
    this.#held = null;
    // A new module from the copy, as the last completed call left it.
    this.#ready = this.#spawn(true);
    held?.reject(new HardnessInterrupted("interrupted"));
    await this.#ready;
  }
}
