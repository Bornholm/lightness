// Publication of the files of the shell, one batch at a time and in order.
//
// A batch is what differs between the published manifest and the files as
// the last completed call left them: a call still running, or one that was
// interrupted, has not reached that copy, so it publishes nothing (AGT-03).
// A batch whose answer was lost is sent again as is, with the same operation
// identifier, and the server does not apply it twice (STO-03).

import { ApiError } from "./api";
import { applyBatch, diff, isEmpty } from "./batch";
import { contentOf, localTree, type ShellSnapshot } from "./files";
import type { Batch, Manifest, Mutation, Origin } from "./types";

export interface PublishApi {
  putBlob(sha: string, bytes: Uint8Array, onProgress?: (sent: number, total: number) => void): Promise<void>;
  commit(batch: Batch): Promise<{ revision: number; replayed: boolean }>;
  saveAgentState(reads: Record<string, string>, cwd: string): Promise<void>;
}

export interface PublishSource {
  /** The files as the last completed call left them. */
  snapshot(): ShellSnapshot;
  /** What the agent has read, and the working directory. */
  agentState(): { reads: Record<string, string>; cwd: string };
}

export type SaveState =
  | { kind: "saved"; revision: number }
  | { kind: "saving"; revision: number; upload?: Upload }
  | { kind: "unsaved"; revision: number; reason: string; code: string }
  | { kind: "readonly"; revision: number; reason?: string };

/** A file on its way to the server, while it is long enough to show. */
export interface Upload {
  /** Workspace path. */
  path: string;
  sent: number;
  total: number;
}

/** From this size on, the progress of a file is shown. */
export const UPLOAD_PROGRESS_BYTES = 256 << 10;

interface InFlight {
  batch: Batch;
  blobs: Map<string, Uint8Array>;
  next: Manifest;
  accounted: [string, Mutation][];
}

export interface PublisherOptions {
  manifest: Manifest;
  revision: number;
  epoch: number;
  writer: boolean;
  /** Generates operation identifiers. */
  newID?: () => string;
}

export class Publisher {
  manifest: Manifest;
  revision: number;
  epoch: number;
  /** Number of batches the server accepted since this tab opened. */
  committed = 0;
  state: SaveState;

  #api: PublishApi;
  #source: PublishSource;
  #newID: () => string;
  #mutations = new Map<string, Mutation>();
  #inflight: InFlight | null = null;
  #queue: Promise<unknown> = Promise.resolve();
  #pending: Promise<boolean> | null = null;
  #savedAgentState = "";
  #listeners = new Set<() => void>();

  constructor(api: PublishApi, source: PublishSource, options: PublisherOptions) {
    this.#api = api;
    this.#source = source;
    this.manifest = options.manifest;
    this.revision = options.revision;
    this.epoch = options.epoch;
    this.#newID = options.newID ?? (() => crypto.randomUUID());
    this.state = options.writer ? { kind: "saved", revision: this.revision } : { kind: "readonly", revision: this.revision };
  }

  subscribe(listener: () => void): () => void {
    this.#listeners.add(listener);
    return () => this.#listeners.delete(listener);
  }

  #set(state: SaveState) {
    this.state = state;
    for (const listener of this.#listeners) listener();
  }

  get writer(): boolean {
    return this.state.kind !== "readonly";
  }

  /** True when a batch was sent and its fate is unknown. */
  get hasInFlight(): boolean {
    return this.#inflight !== null;
  }

  /** The agent state last sent to the server, to tell whether it changed. */
  rememberAgentState(reads: Record<string, string>, cwd: string) {
    this.#savedAgentState = JSON.stringify([sorted(reads), cwd]);
  }

  /** Records what war_take reported. The first change of a path wins. */
  addMutations(mutations: Record<string, Mutation> | undefined) {
    for (const [path, mutation] of Object.entries(mutations ?? {})) {
      if (!this.#mutations.has(path)) this.#mutations.set(path, mutation);
    }
  }

  /**
   * True when a change of the agent or of an extension waits to be
   * published. A file a person adds alone is not one: the agent need not
   * wait for it.
   */
  get agentPending(): boolean {
    for (const mutation of this.#mutations.values()) if (mutation.origin !== "human") return true;
    return false;
  }

  /** Mutations not settled by a published batch yet. */
  get pendingMutations(): ReadonlyMap<string, Mutation> {
    return this.#mutations;
  }

  readOnly(reason?: string) {
    this.#inflight = null;
    this.#set({ kind: "readonly", revision: this.revision, reason });
  }

  /**
   * Publishes what changed. Calls made while a batch is on its way are
   * merged into the next one. Resolves to true once everything up to the
   * call is published, false when it could not be.
   */
  publish(fallback: Origin = "agent"): Promise<boolean> {
    if (this.#pending) return this.#pending;
    const pending = this.#queue.then(() => {
      this.#pending = null;
      return this.#run(fallback);
    });
    this.#pending = pending;
    this.#queue = pending.catch(() => false);
    return pending;
  }

  /** Resolves once no batch is on its way. */
  async idle(): Promise<void> {
    await this.#queue;
  }

  async #run(fallback: Origin): Promise<boolean> {
    if (this.state.kind === "readonly") return false;
    this.#set({ kind: "saving", revision: this.revision });

    try {
      // A batch left over from a lost answer goes first, unchanged.
      for (let round = 0; round < 8; round++) {
        if (!this.#inflight && !(await this.#prepare(fallback))) break;
        await this.#send(this.#inflight!);
      }
      await this.#saveAgentState();
      this.#set({ kind: "saved", revision: this.revision });
      return true;
    } catch (err) {
      this.#fail(err);
      return false;
    }
  }

  /** Builds the next batch. False when there is nothing to publish. */
  async #prepare(fallback: Origin): Promise<boolean> {
    const snapshot = this.#source.snapshot();
    const mutations = new Map(this.#mutations);
    const changes = diff(this.manifest, await localTree(snapshot), mutations, fallback);

    if (isEmpty(changes)) {
      this.#settle([...mutations]);
      return false;
    }

    const blobs = new Map<string, Uint8Array>();
    for (const upsert of changes.upserts) {
      if (upsert.dir || !upsert.sha256 || !changes.blobs.includes(upsert.sha256) || blobs.has(upsert.sha256)) continue;
      const bytes = contentOf(snapshot, upsert.path);
      if (bytes) blobs.set(upsert.sha256, bytes);
    }

    this.#inflight = {
      batch: {
        operation_id: this.#newID(),
        base_revision: this.revision,
        lease_epoch: this.epoch,
        removed: changes.removed,
        upserts: changes.upserts,
      },
      blobs,
      next: applyBatch(this.manifest, changes),
      accounted: [...mutations],
    };
    return true;
  }

  async #send(inflight: InFlight) {
    for (const [sha, bytes] of inflight.blobs) {
      const path = inflight.batch.upserts.find((u) => u.sha256 === sha)?.path ?? "";
      let shown = -1;
      const progress = (sent: number, total: number) => {
        const percent = Math.floor((sent * 100) / Math.max(1, total));
        if (percent === shown) return;
        shown = percent;
        this.#set({ kind: "saving", revision: this.revision, upload: { path, sent, total } });
      };
      await this.#api.putBlob(sha, bytes, bytes.byteLength >= UPLOAD_PROGRESS_BYTES ? progress : undefined);
      if (this.state.kind === "saving" && this.state.upload) this.#set({ kind: "saving", revision: this.revision });
    }
    const result = await this.#api.commit(inflight.batch);
    this.manifest = inflight.next;
    this.revision = result.revision;
    this.committed++;
    this.#settle(inflight.accounted);
    this.#inflight = null;
  }

  #settle(accounted: [string, Mutation][]) {
    for (const [path, mutation] of accounted) {
      if (this.#mutations.get(path) === mutation) this.#mutations.delete(path);
    }
  }

  async #saveAgentState() {
    const { reads, cwd } = this.#source.agentState();
    const key = JSON.stringify([sorted(reads), cwd]);
    if (key === this.#savedAgentState) return;
    await this.#api.saveAgentState(reads, cwd);
    this.#savedAgentState = key;
  }

  #fail(err: unknown) {
    if (err instanceof ApiError) {
      if (err.code === "lease_lost") {
        this.readOnly(err.message);
        return;
      }
      // The same batch may be sent again only if the server may not have
      // judged it. A refusal is final: the next attempt builds a new batch.
      if (!err.transient) this.#inflight = null;
      this.#set({ kind: "unsaved", revision: this.revision, reason: err.message, code: err.code });
      return;
    }
    this.#inflight = null;
    console.error("publication failed", err);
    this.#set({
      kind: "unsaved",
      revision: this.revision,
      reason: "Les changements n'ont pas pu être préparés.",
      code: "internal",
    });
  }
}

function sorted(record: Record<string, string>): [string, string][] {
  return Object.entries(record).sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0));
}
