import { beforeEach, describe, expect, it } from "vitest";
import { ApiError } from "../src/lib/api";
import { HOME, manifestToSnapshot, sha256 } from "../src/lib/files";
import { Publisher, type PublishApi, UPLOAD_PROGRESS_BYTES } from "../src/lib/publisher";
import { Shell } from "../src/lib/shell";
import type { Batch, Manifest } from "../src/lib/types";
import { haveWasm, NodeWorker } from "./nodeWorker";

const text = (s: string) => new TextEncoder().encode(s);

/** A server that holds blobs and applies batches the way the real one checks them. */
class FakeServer implements PublishApi {
  blobs = new Map<string, Uint8Array>();
  commits: Batch[] = [];
  applied = new Map<string, number>();
  revision = 1;
  epoch = 1;
  agentStates: { reads: Record<string, string>; cwd: string }[] = [];
  /** Set to make the next commit fail this way. */
  failNext: ApiError | null = null;
  /** Set to lose the answer of the next commit after applying it. */
  loseNextAnswer = false;

  constructor(public manifest: Manifest = {}) {}

  async putBlob(sha: string, bytes: Uint8Array, _onProgress?: (sent: number, total: number) => void) {
    expect(await sha256(bytes)).toBe(sha);
    this.blobs.set(sha, bytes);
  }

  async commit(batch: Batch) {
    this.commits.push(structuredClone(batch));
    const previous = this.applied.get(batch.operation_id);
    if (previous !== undefined) return { revision: previous, replayed: true };
    if (this.failNext) {
      const err = this.failNext;
      this.failNext = null;
      throw err;
    }
    if (batch.lease_epoch !== this.epoch) throw new ApiError(409, { code: "lease_lost", message: "Un autre onglet a repris l'écriture." });
    if (batch.base_revision !== this.revision) throw new ApiError(409, { code: "revision_conflict", message: "conflit" });
    for (const u of batch.upserts) {
      const published = this.manifest[u.path];
      if (published && !published.dir && u.origin !== "human" && u.read_version !== published.sha256) {
        throw new ApiError(409, { code: "stale_read", message: `stale ${u.path}`, path: u.path });
      }
      if (!u.dir && !this.blobs.has(u.sha256!)) throw new ApiError(422, { code: "missing_blob", message: "missing" });
    }
    const next: Manifest = { ...this.manifest };
    for (const r of batch.removed) for (const p of Object.keys(next)) if (p === r.path || p.startsWith(r.path + "/")) delete next[p];
    for (const u of batch.upserts) next[u.path] = u.dir ? { dir: true } : { sha256: u.sha256, size: u.size, mode: u.mode };
    this.manifest = next;
    this.revision++;
    this.applied.set(batch.operation_id, this.revision);
    if (this.loseNextAnswer) {
      this.loseNextAnswer = false;
      throw new ApiError(0, { code: "network", message: "Le serveur ne répond pas." });
    }
    return { revision: this.revision, replayed: false };
  }

  async saveAgentState(reads: Record<string, string>, cwd: string) {
    this.agentStates.push({ reads, cwd });
  }
}

interface Rig {
  server: FakeServer;
  worker: NodeWorker;
  shell: Shell;
  publisher: Publisher;
}

async function rig(files: Record<string, string> = {}): Promise<Rig> {
  const server = new FakeServer();
  for (const [path, content] of Object.entries(files)) {
    const sha = await sha256(text(content));
    server.blobs.set(sha, text(content));
    server.manifest[path] = { sha256: sha, size: text(content).length, mode: 0o644 };
  }
  const snapshot = await manifestToSnapshot(server.manifest, HOME, async (sha) => server.blobs.get(sha)!);
  const worker = await NodeWorker.start(snapshot);
  let shell!: Shell;
  let ids = 0;
  const publisher = new Publisher(
    server,
    { snapshot: () => worker.snapshot(), agentState: () => ({ reads: shell.reads, cwd: shell.cwd }) },
    { manifest: { ...server.manifest }, revision: server.revision, epoch: server.epoch, writer: true, newID: () => `op-${++ids}` },
  );
  shell = new Shell(worker, publisher, {}, HOME);
  await shell.loadReads({});
  return { server, worker, shell, publisher };
}

describe.skipIf(!haveWasm)("publication with the real module", () => {
  let r: Rig;

  describe("loading", () => {
    it("does not report the files of the manifest as changes", async () => {
      r = await rig({ "a.md": "a", "d/b.md": "b" });
      const ok = await r.publisher.publish("agent");
      expect(r.publisher.state).toEqual({ kind: "saved", revision: 1 });
      expect(ok).toBe(true);
      expect(r.server.commits).toEqual([]);
      expect(r.publisher.pendingMutations.size).toBe(0);
    });
  });

  describe("uploads", () => {
    it("shows the progress of a large file, and tells a person's file from the agent's", async () => {
      r = await rig();
      const putBlob = r.server.putBlob.bind(r.server);
      r.server.putBlob = async (sha, bytes, onProgress) => {
        onProgress?.(bytes.byteLength / 2, bytes.byteLength);
        await putBlob(sha, bytes);
      };
      const seen: unknown[] = [];
      r.publisher.subscribe(() => seen.push(r.publisher.state));

      await r.shell.run({ op: "write_file", path: "charte.txt", content: "x".repeat(UPLOAD_PROGRESS_BYTES) }, "human");
      expect(r.publisher.agentPending).toBe(false);
      expect(await r.publisher.publish("human")).toBe(true);

      expect(seen).toContainEqual({ kind: "saving", revision: 1, upload: { path: "charte.txt", sent: UPLOAD_PROGRESS_BYTES / 2, total: UPLOAD_PROGRESS_BYTES } });
      expect(r.publisher.state).toEqual({ kind: "saved", revision: 2 });

      // A person's pending change does not hide the agent's on the same path.
      await r.shell.run({ op: "write_file", path: "commun.md", content: "personne\n" }, "human");
      await r.shell.run({ op: "read_file", path: "commun.md" }, "agent");
      await r.shell.run({ op: "exec", script: "true" }, "agent");
      await r.shell.run({ op: "write_file", path: "commun.md", content: "agent\n" }, "agent");
      expect(r.publisher.agentPending).toBe(true);
      expect(await r.publisher.publish("agent")).toBe(true);
      expect(r.publisher.agentPending).toBe(false);

      await r.shell.run({ op: "write_file", path: "notes.md", content: "court\n" }, "agent");
      expect(r.publisher.agentPending).toBe(true);
      seen.length = 0;
      expect(await r.publisher.publish("agent")).toBe(true);
      expect(seen.some((state) => (state as { upload?: unknown }).upload)).toBe(false);
      expect(r.publisher.agentPending).toBe(false);
    });
  });

  describe("lease lost during an upload", () => {
    it("stays read-only whatever progress comes after", async () => {
      r = await rig();
      let progress: ((sent: number, total: number) => void) | undefined;
      let release = () => {};
      const putBlob = r.server.putBlob.bind(r.server);
      r.server.putBlob = async (sha, bytes, onProgress) => {
        progress = onProgress;
        await new Promise<void>((resolve) => (release = resolve));
        await putBlob(sha, bytes);
      };

      await r.shell.run({ op: "write_file", path: "charte.txt", content: "y".repeat(UPLOAD_PROGRESS_BYTES) }, "human");
      const publication = r.publisher.publish("human");
      await expect.poll(() => progress !== undefined).toBe(true);
      progress!(10, UPLOAD_PROGRESS_BYTES);
      expect(r.publisher.state.kind).toBe("saving");

      r.publisher.readOnly("Un autre onglet a repris l'écriture.");
      progress!(UPLOAD_PROGRESS_BYTES / 2, UPLOAD_PROGRESS_BYTES);
      expect(r.publisher.state.kind).toBe("readonly");
      expect(r.publisher.writer).toBe(false);
      expect(r.publisher.uploading).toBe(true);
      release();

      // The end of the run leaves it read-only too, and sends no commit
      // with the lost lease.
      expect(await publication).toBe(false);
      expect(r.publisher.state.kind).toBe("readonly");
      expect(r.publisher.writer).toBe(false);
      expect(r.publisher.uploading).toBe(false);
      expect(r.server.commits).toEqual([]);
    });
  });

  describe("batches", () => {
    beforeEach(async () => {
      r = await rig({ "rapport.md": "v1\n" });
    });

    it("publishes a file the agent created, with its content, then the agent state", async () => {
      await r.shell.run({ op: "write_file", path: "notes.md", content: "bonjour\n" }, "agent");
      expect(await r.publisher.publish("agent")).toBe(true);

      expect(r.server.commits).toHaveLength(1);
      const [batch] = r.server.commits;
      expect(batch).toMatchObject({ operation_id: "op-1", base_revision: 1, lease_epoch: 1, removed: [] });
      expect(batch.upserts).toEqual([{ path: "notes.md", sha256: await sha256(text("bonjour\n")), size: 8, mode: 0o644, origin: "agent" }]);
      expect(r.server.manifest["notes.md"]).toBeDefined();
      expect(r.publisher.state).toEqual({ kind: "saved", revision: 2 });
      // The agent knows the version it wrote.
      expect(r.server.agentStates.at(-1)?.reads[`${HOME}/notes.md`]).toBe(await sha256(text("bonjour\n")));
    });

    it("sends the version the agent read when it overwrites a file", async () => {
      await r.shell.run({ op: "read_file", path: "rapport.md" }, "agent");
      await r.shell.run({ op: "exec", script: "echo v2 > rapport.md" }, "agent");
      expect(await r.publisher.publish("agent")).toBe(true);
      expect(r.server.commits[0].upserts[0]).toMatchObject({ path: "rapport.md", origin: "agent", read_version: await sha256(text("v1\n")) });
    });

    it("AC-06: after a change by the user, the agent's overwrite is refused and the recent version stays", async () => {
      await r.shell.run({ op: "read_file", path: "rapport.md" }, "agent");
      await r.shell.run({ op: "write_file", path: "rapport.md", content: "version humaine\n" }, "human");
      expect(await r.publisher.publish("human")).toBe(true);
      expect(r.server.commits[0].upserts[0]).toMatchObject({ path: "rapport.md", origin: "human" });

      await expect(r.shell.run({ op: "write_file", path: "rapport.md", content: "écrasé\n" }, "agent")).rejects.toThrow(/read it again before changing it/);
      const shell = await r.shell.run({ op: "exec", script: "echo écrasé > rapport.md" }, "agent");
      expect(shell.result.exit_code).not.toBe(0);

      expect(await r.publisher.publish("agent")).toBe(true);
      expect(r.server.commits).toHaveLength(1);
      const published = r.server.blobs.get(r.server.manifest["rapport.md"].sha256!)!;
      expect(new TextDecoder().decode(published)).toBe("version humaine\n");
    });

    it("removes a directory with the versions of the files the agent had read", async () => {
      r = await rig({ "d/x.txt": "x", "d/y.txt": "y" });
      await r.shell.run({ op: "exec", script: "cat d/x.txt d/y.txt > /dev/null" }, "agent");
      await r.shell.run({ op: "exec", script: "rm -r d" }, "agent");
      expect(await r.publisher.publish("agent")).toBe(true);
      expect(r.server.commits[0].removed).toEqual([
        { path: "d", origin: "agent", read_versions: { "d/x.txt": await sha256(text("x")), "d/y.txt": await sha256(text("y")) } },
      ]);
      expect(r.server.manifest).toEqual({});
    });

    it("publishes nothing of /tmp", async () => {
      await r.shell.run({ op: "exec", script: "echo brouillon > /tmp/b.txt" }, "agent");
      expect(await r.publisher.publish("agent")).toBe(true);
      expect(r.server.commits).toEqual([]);
    });

    it("sends the same batch again after a lost answer, and the server does not apply it twice", async () => {
      await r.shell.run({ op: "write_file", path: "a.md", content: "a" }, "agent");
      r.server.loseNextAnswer = true;
      expect(await r.publisher.publish("agent")).toBe(false);
      expect(r.publisher.state).toMatchObject({ kind: "unsaved", code: "network" });
      expect(r.publisher.hasInFlight).toBe(true);

      // More work happens before the retry: it goes in a later batch.
      await r.shell.run({ op: "write_file", path: "b.md", content: "b" }, "agent");
      expect(await r.publisher.publish("agent")).toBe(true);

      const [first, replay, second] = r.server.commits;
      expect(replay).toEqual(first);
      expect(second.operation_id).not.toBe(first.operation_id);
      expect(second.base_revision).toBe(2);
      expect(second.upserts.map((u) => u.path)).toEqual(["b.md"]);
      expect(r.server.revision).toBe(3);
      expect(r.publisher.state).toEqual({ kind: "saved", revision: 3 });
    });

    it("builds a new batch after a refusal, keeping the mutations", async () => {
      await r.shell.run({ op: "write_file", path: "a.md", content: "a" }, "agent");
      r.server.failNext = new ApiError(422, { code: "quota_exceeded", message: "Limite dépassée (max_files). Rien n'a été enregistré." });
      expect(await r.publisher.publish("agent")).toBe(false);
      expect(r.publisher.state).toMatchObject({ kind: "unsaved", reason: "Limite dépassée (max_files). Rien n'a été enregistré." });
      expect(r.publisher.hasInFlight).toBe(false);
      expect(r.publisher.pendingMutations.size).toBe(1);

      expect(await r.publisher.publish("agent")).toBe(true);
      expect(r.server.commits.map((b) => b.operation_id)).toEqual(["op-1", "op-2"]);
      expect(r.server.commits[1].upserts[0]).toMatchObject({ path: "a.md", origin: "agent" });
      expect(r.publisher.pendingMutations.size).toBe(0);
    });

    it("goes read only when the lease is lost", async () => {
      r.server.epoch = 2;
      await r.shell.run({ op: "write_file", path: "a.md", content: "a" }, "agent");
      expect(await r.publisher.publish("agent")).toBe(false);
      expect(r.publisher.state.kind).toBe("readonly");
      expect(await r.publisher.publish("agent")).toBe(false);
      expect(r.server.commits).toHaveLength(1);
    });

    it("sends one batch at a time, in order", async () => {
      await r.shell.run({ op: "write_file", path: "a.md", content: "a" }, "agent");
      const first = r.publisher.publish("agent");
      await r.shell.run({ op: "write_file", path: "b.md", content: "b" }, "human");
      const second = r.publisher.publish("human");
      const third = r.publisher.publish("human");
      expect(third).toBe(second);
      expect(await Promise.all([first, second])).toEqual([true, true]);
      expect(r.server.commits.map((b) => b.base_revision)).toEqual([1, 2]);
    });
  });

  describe("stop (AGT-03)", () => {
    it("publishes nothing of an interrupted script, and keeps the reads", async () => {
      r = await rig({ "rapport.md": "v1\n" });
      await r.shell.run({ op: "read_file", path: "rapport.md" }, "agent");
      await r.shell.run({ op: "write_file", path: "avant.md", content: "avant" }, "agent");
      expect(await r.publisher.publish("agent")).toBe(true);
      expect(r.server.commits).toHaveLength(1);

      // The script writes, but is stopped before it completes.
      r.worker.holdNext = true;
      const running = r.shell.run({ op: "exec", script: "echo pendant > pendant.md; echo écrasé > rapport.md" }, "agent");
      await new Promise((resolve) => setTimeout(resolve, 0));
      expect(r.worker.holding).toBe(true);
      expect(await r.shell.interrupt()).toBe(true);
      await expect(running).rejects.toThrow("interrupted");

      expect(await r.publisher.publish("agent")).toBe(true);
      expect(r.server.commits).toHaveLength(1);
      const files = r.shell.snapshot().entries.map((e) => e.path);
      expect(files).not.toContain(`${HOME}/pendant.md`);

      // The new module knows what the agent had read: it may still write.
      await r.shell.run({ op: "write_file", path: "rapport.md", content: "v2\n" }, "agent");
      expect(await r.publisher.publish("agent")).toBe(true);
      expect(r.server.commits[1].upserts).toEqual([
        expect.objectContaining({ path: "rapport.md", origin: "agent", read_version: await sha256(text("v1\n")) }),
      ]);
    });
  });
});
