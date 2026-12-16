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

  it("gives each caller its version, and keeps the newest", async () => {
    const { images, revoked } = cache();
    const old = images.get("a.png", "v1");
    const fresh = images.get("a.png", "v2");
    const [a, b] = await Promise.all([old, fresh]);
    expect(a).not.toBe(b);
    expect(revoked).toEqual([a]);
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
    expect(revoked).toEqual([first, b]);
    expect(images.cached("a.png", "v3")).toBe(c);
  });

  it("keeps an older read that succeeds while a newer one fails", async () => {
    const fail = new Set<string>();
    const { images, revoked } = cache(fail);
    const first = await images.get("a.png", "v1");
    const v2 = images.get("a.png", "v2");
    fail.add("a.png");
    const v3 = images.get("a.png", "v3");
    const [second] = await Promise.allSettled([v2, v3]);
    expect(second.status).toBe("fulfilled");
    const url = (second as PromiseFulfilledResult<string>).value;
    expect(images.cached("a.png", "v2")).toBe(url);
    expect(revoked).toEqual([first]);
  });

  it("keeps an older read that ends after a newer one failed", async () => {
    let release = () => {};
    const gate = new Promise<void>((resolve) => (release = resolve));
    let calls = 0;
    const images = new ImageCache(
      async () => {
        const n = ++calls;
        if (n === 1) await gate;
        if (n === 2) throw new Error("absent");
        return new Uint8Array([n]);
      },
      () => "blob:v2",
      () => {},
    );
    const v2 = images.get("a.png", "v2");
    await expect(images.get("a.png", "v3")).rejects.toThrow("absent");
    release();
    expect(await v2).toBe("blob:v2");
    expect(images.cached("a.png", "v2")).toBe("blob:v2");
  });

  it("never releases a URL an image shows", async () => {
    const { images, revoked } = cache();
    const a = await images.get("a.png", "v1");
    images.hold(a);
    const b = await images.get("a.png", "v2");
    expect(revoked).toEqual([]);
    images.release(a);
    expect(revoked).toEqual([a]);
    // The newest stays for the next image, held or not.
    images.hold(b);
    images.release(b);
    expect(revoked).toEqual([a]);
    expect(images.cached("a.png", "v2")).toBe(b);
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
