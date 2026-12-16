import { describe, expect, it } from "vitest";
import { ImageCache } from "../src/lib/imagecache";

function cache(fail = new Set<string>()) {
  const reads: string[] = [];
  const revoked: string[] = [];
  let n = 0;
  const images = new ImageCache(
    async (path) => {
      reads.push(path);
      if (fail.has(path)) throw new Error("absent");
      return new Uint8Array([1]);
    },
    () => `blob:${++n}`,
    (url) => revoked.push(url),
  );
  return { images, reads, revoked };
}

describe("ImageCache", () => {
  it("reads an image once per version, cited twice or mounted again", async () => {
    const { images, reads } = cache();
    const [a, b] = await Promise.all([images.get("img/a.png", "v1"), images.get("img/a.png", "v1")]);
    expect(a).toBe(b);
    expect(images.cached("img/a.png", "v1")).toBe(a);
    expect(await images.get("img/a.png", "v1")).toBe(a);
    expect(reads).toEqual(["img/a.png"]);
  });

  it("reads a changed file again and releases the old URL", async () => {
    const { images, reads, revoked } = cache();
    const first = await images.get("a.png", "v1");
    const second = await images.get("a.png", "v2");
    expect(second).not.toBe(first);
    expect(revoked).toEqual([first]);
    expect(images.cached("a.png", "v1")).toBeUndefined();
    expect(reads).toHaveLength(2);
  });

  it("gives the newer version to who asked for an older one still being read", async () => {
    const { images, revoked } = cache();
    const old = images.get("a.png", "v1");
    const fresh = images.get("a.png", "v2");
    const [a, b] = await Promise.all([old, fresh]);
    expect(a).toBe(b);
    expect(revoked).not.toContain(b);
    expect(images.cached("a.png", "v2")).toBe(b);
  });

  it("keeps the URL shown when the read of a newer version fails", async () => {
    const fail = new Set<string>();
    const { images, revoked } = cache(fail);
    const first = await images.get("a.png", "v1");
    fail.add("a.png");
    await expect(images.get("a.png", "v2")).rejects.toThrow("absent");
    expect(revoked).toEqual([]);
    expect(images.cached("a.png", "v1")).toBe(first);
  });

  it("releases the URL shown once, when the newest of several versions is read", async () => {
    const { images, revoked } = cache();
    const first = await images.get("a.png", "v1");
    const v2 = images.get("a.png", "v2");
    const v3 = images.get("a.png", "v3");
    const [b, c] = await Promise.all([v2, v3]);
    expect(b).toBe(c);
    expect(revoked.filter((url) => url === first)).toHaveLength(1);
    expect(revoked).not.toContain(c);
  });

  it("keeps the version read when a newer read fails while an older one is under way", async () => {
    const fail = new Set<string>();
    const { images, revoked } = cache(fail);
    const first = await images.get("a.png", "v1");
    const v2 = images.get("a.png", "v2");
    fail.add("a.png");
    const v3 = images.get("a.png", "v3");
    await Promise.allSettled([v2, v3]);
    expect(images.cached("a.png", "v1")).toBe(first);
    expect(revoked).not.toContain(first);
  });

  it("tries again after a failed read", async () => {
    const fail = new Set(["a.png"]);
    const { images, reads } = cache(fail);
    await expect(images.get("a.png", "v1")).rejects.toThrow("absent");
    fail.clear();
    expect(await images.get("a.png", "v1")).toMatch(/^blob:/);
    expect(reads).toHaveLength(2);
  });
});
