import { afterEach, expect, test, vi } from "vitest";
import { STALL_MS, warm } from "../src/lib/download";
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
  expect(await warm("/x", (n) => seen.push(n))).toBe(true);
  expect(seen).toEqual([3, 7]);

  vi.stubGlobal("fetch", async () => Promise.reject(new Error("coupé")));
  await expect(warm("/x", () => {})).resolves.toBe(false);
});

test("a download that hangs is given up, and so is one nobody waits for", async () => {
  vi.useFakeTimers();
  try {
    vi.stubGlobal("fetch", async (_: string, init: RequestInit) => {
      const body = new ReadableStream({
        start(c) {
          c.enqueue(new Uint8Array(3));
          init.signal!.addEventListener("abort", () => c.error(new Error("abandon")));
        },
      });
      return new Response(body);
    });
    const seen: number[] = [];
    const hung = warm("/x", (n) => seen.push(n));
    await vi.advanceTimersByTimeAsync(STALL_MS + 1);
    expect(await hung).toBe(false);
    expect(seen).toEqual([3]);

    const stop = new AbortController();
    const dropped = warm("/x", () => {}, stop.signal);
    await vi.advanceTimersByTimeAsync(1);
    stop.abort();
    expect(await dropped).toBe(false);
  } finally {
    vi.useRealTimers();
  }
});
