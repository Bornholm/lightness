import { describe, expect, it } from "vitest";
import { applyBatch, diff } from "../src/lib/batch";
import { encodeBase64, localTree, sha256, type ShellSnapshot } from "../src/lib/files";
import type { Manifest, Mutation } from "../src/lib/types";

const text = (s: string) => new TextEncoder().encode(s);
const sha = (s: string) => sha256(text(s));

async function tree(files: Record<string, string | null>, extra: ShellSnapshot["entries"] = []) {
  const entries: ShellSnapshot["entries"] = [{ path: "/home", is_dir: true }, { path: "/home/user", is_dir: true }, ...extra];
  for (const [path, content] of Object.entries(files)) {
    entries.push(content === null ? { path: `/home/user/${path}`, is_dir: true } : { path: `/home/user/${path}`, data: encodeBase64(text(content)) });
  }
  return localTree({ cwd: "/home/user", entries });
}

async function manifest(files: Record<string, string | null>): Promise<Manifest> {
  const out: Manifest = {};
  for (const [path, content] of Object.entries(files)) {
    out[path] = content === null ? { dir: true } : { sha256: await sha(content), size: text(content).length, mode: 0o644 };
  }
  return out;
}

const muts = (record: Record<string, Mutation>) => new Map(Object.entries(record).map(([p, m]) => [`/home/user/${p}`, m]));

describe("diff", () => {
  it("publishes nothing for files restored as they were", async () => {
    // Paths imply their directories; modes left out are the defaults.
    const base = await manifest({ "a/b.txt": "b", "c.txt": "c" });
    delete base["c.txt"].mode;
    const changes = diff(base, await tree({ a: null, "a/b.txt": "b", "c.txt": "c" }), new Map(), "agent");
    expect(changes.removed).toEqual([]);
    expect(changes.upserts).toEqual([]);
  });

  it("ignores what lives outside the workspace", async () => {
    const local = await tree({}, [{ path: "/tmp", is_dir: true }, { path: "/tmp/scratch", data: encodeBase64(text("x")) }]);
    expect(local.size).toBe(0);
  });

  it("gives a new file of the agent no read version, and asks for its content", async () => {
    const changes = diff({}, await tree({ "notes.md": "bonjour\n" }), muts({ "notes.md": { origin: "agent" } }), "agent");
    expect(changes.upserts).toEqual([
      { path: "notes.md", sha256: await sha("bonjour\n"), size: 8, mode: 0o644, origin: "agent" },
    ]);
    expect(changes.blobs).toEqual([await sha("bonjour\n")]);
    expect(changes.removed).toEqual([]);
  });

  it("carries the version the agent read when it overwrites a file", async () => {
    const v1 = await sha("v1");
    const changes = diff(await manifest({ "r.md": "v1" }), await tree({ "r.md": "v2" }), muts({ "r.md": { origin: "agent", read_version: v1 } }), "agent");
    expect(changes.upserts).toHaveLength(1);
    expect(changes.upserts[0]).toMatchObject({ path: "r.md", origin: "agent", read_version: v1 });
  });

  it("sends no read version for the user", async () => {
    const changes = diff(await manifest({ "r.md": "v1" }), await tree({ "r.md": "v2" }), muts({ "r.md": { origin: "human" } }), "human");
    expect(changes.upserts[0].origin).toBe("human");
    expect(changes.upserts[0].read_version).toBeUndefined();
  });

  it("attributes a change nobody reported to the agent, without a version, so the server refuses it", async () => {
    const changes = diff(await manifest({ "r.md": "v1" }), await tree({ "r.md": "v2" }), new Map(), "human");
    expect(changes.upserts[0]).toMatchObject({ origin: "agent" });
    expect(changes.upserts[0].read_version).toBeUndefined();
  });

  it("does not upload a content the server already holds", async () => {
    const changes = diff(await manifest({ "a.md": "same" }), await tree({ "a.md": "same", "b.md": "same" }), muts({ "b.md": { origin: "agent" } }), "agent");
    expect(changes.upserts.map((u) => u.path)).toEqual(["b.md"]);
    expect(changes.blobs).toEqual([]);
  });

  it("removes a directory with the versions of every file it held", async () => {
    const [x, y] = [await sha("x"), await sha("y")];
    const base = await manifest({ d: null, "d/x.txt": "x", "d/sub/y.txt": "y", "keep.txt": "k" });
    const changes = diff(
      base,
      await tree({ "keep.txt": "k" }),
      muts({ "d/x.txt": { origin: "agent", read_version: x }, "d/sub/y.txt": { origin: "agent", read_version: y } }),
      "agent",
    );
    expect(changes.removed).toEqual([{ path: "d", origin: "agent", read_versions: { "d/sub/y.txt": y, "d/x.txt": x } }]);
    expect(changes.upserts).toEqual([]);
  });

  it("removes the files of the user apart, ahead of the directory the agent removed", async () => {
    const x = await sha("x");
    const base = await manifest({ "d/x.txt": "x", "d/y.txt": "y" });
    const changes = diff(base, await tree({}), muts({ "d/x.txt": { origin: "agent", read_version: x }, "d/y.txt": { origin: "human" } }), "agent");
    expect(changes.removed).toEqual([
      { path: "d/y.txt", origin: "human" },
      { path: "d", origin: "agent", read_versions: { "d/x.txt": x } },
    ]);
  });

  it("replaces a file by a directory", async () => {
    const v = await sha("f");
    const changes = diff(await manifest({ f: "f" }), await tree({ f: null, "f/in.txt": "i" }), muts({ f: { origin: "agent", read_version: v }, "f/in.txt": { origin: "agent" } }), "agent");
    expect(changes.removed).toEqual([{ path: "f", origin: "agent", read_versions: { f: v } }]);
    expect(changes.upserts.map((u) => [u.path, !!u.dir])).toEqual([
      ["f", true],
      ["f/in.txt", false],
    ]);
  });

  it("publishes an empty directory", async () => {
    const changes = diff({}, await tree({ vide: null }), new Map(), "human");
    expect(changes.upserts).toEqual([{ path: "vide", dir: true, mode: 0o755, origin: "human" }]);
  });

  it("publishes a change of mode alone", async () => {
    const base = await manifest({ "s.sh": "echo" });
    const local = await tree({}, [{ path: "/home/user/s.sh", data: encodeBase64(text("echo")), mode: 0o755 }]);
    const changes = diff(base, local, muts({ "s.sh": { origin: "human" } }), "human");
    expect(changes.upserts).toMatchObject([{ path: "s.sh", mode: 0o755 }]);
    expect(changes.blobs).toEqual([]);
  });

  it("settles every mutation it was given, even one that changed nothing", async () => {
    const changes = diff(await manifest({ "a.md": "a" }), await tree({ "a.md": "a" }), muts({ "a.md": { origin: "agent", read_version: "x" } }), "agent");
    expect(changes.accounted).toEqual(["/home/user/a.md"]);
  });
});

describe("applyBatch", () => {
  it("computes the manifest the server publishes", async () => {
    const base = await manifest({ "d/x": "x", "d/y": "y", z: "z" });
    const next = applyBatch(base, {
      removed: [{ path: "d", origin: "agent" }],
      upserts: [{ path: "n", sha256: "ab", size: 2, mode: 0o644, origin: "agent" }],
    });
    expect(Object.keys(next).sort()).toEqual(["n", "z"]);
    expect(next.n).toEqual({ sha256: "ab", size: 2, mode: 0o644 });
  });
});
