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

  it("tries again after a failed read", async () => {
    const fail = new Set(["a.png"]);
    const { images, reads } = cache(fail);
    await expect(images.get("a.png", "v1")).rejects.toThrow("absent");
    fail.clear();
    expect(await images.get("a.png", "v1")).toMatch(/^blob:/);
    expect(reads).toHaveLength(2);
  });
});
