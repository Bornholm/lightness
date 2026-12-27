import { afterEach, expect, test, vi } from "vitest";
import { warm } from "../src/lib/download";
import { HOME, manifestToSnapshot } from "../src/lib/files";

afterEach(() => vi.unstubAllGlobals());

test("the files say how many came, one download for the same content", async () => {
  const manifest = { "a.txt": { sha256: "1" }, "b.txt": { sha256: "1" }, "d/c.txt": { sha256: "2" }, e: { dir: true } } as any;
  const seen: string[] = [];
  await manifestToSnapshot(manifest, HOME, async () => new Uint8Array([1]), (done, total) => seen.push(`${done}/${total}`));
  expect(seen).toEqual(["0/2", "1/2", "2/2"]);
});

test("a file that fails still fails the opening", async () => {
  const manifest = { "a.txt": { sha256: "1" } } as any;
  await expect(manifestToSnapshot(manifest, HOME, async () => Promise.reject(new Error("coupé")), () => {})).rejects.toThrow("coupé");
});

test("the early download counts its bytes, and its failure stays quiet", async () => {
  const body = new ReadableStream({
    start(c) {
      c.enqueue(new Uint8Array(3));
      c.enqueue(new Uint8Array(4));
      c.close();
    },
  });
  vi.stubGlobal("fetch", async () => new Response(body));
  const seen: number[] = [];
  await warm("/x", (n) => seen.push(n));
  expect(seen).toEqual([3, 7]);

  vi.stubGlobal("fetch", async () => Promise.reject(new Error("coupé")));
  await expect(warm("/x", () => {})).resolves.toBeUndefined();
});
