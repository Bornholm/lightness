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

// get() hands over a URL held for its caller, who releases it once it no
// longer shows it.
describe("ImageCache", () => {
  it("reads an image once per version, cited twice or mounted again", async () => {
    const { images, reads } = cache();
    const [a, b] = await Promise.all([images.get("img/a.png", "v1"), images.get("img/a.png", "v1")]);
    expect(a).toBe(b);
    expect(images.cached("img/a.png", "v1")).toBe(a);
    expect(await images.get("img/a.png", "v1")).toBe(a);
    expect(reads).toEqual(["img/a.png"]);
  });

  it("releases the old URL of a changed file once no image holds it", async () => {
    const { images, reads, revoked } = cache();
    const first = await images.get("a.png", "v1");
    const second = await images.get("a.png", "v2");
    expect(second).not.toBe(first);
    expect(images.cached("a.png", "v1")).toBeUndefined();
    expect(revoked).toEqual([]);
    images.release(first);
    expect(revoked).toEqual([first]);
    // The newest stays for the next image, held or not.
    images.release(second);
    expect(revoked).toEqual([first]);
    expect(images.cached("a.png", "v2")).toBe(second);
    expect(reads).toHaveLength(2);
  });

  it("never revokes a URL between its reading and its showing", async () => {
    let release = () => {};
    const gate = new Promise<void>((resolve) => (release = resolve));
    const revoked: string[] = [];
    let calls = 0;
    const images = new ImageCache(
      async () => {
        // The newer read ends first, right after the older one.
        if (++calls === 1) await gate;
        return new Uint8Array([calls]);
      },
      (() => {
        let n = 0;
        return () => `blob:${++n}`;
      })(),
      (url) => revoked.push(url),
    );
    const older = images.get("a.png", "v1");
    const newer = images.get("a.png", "v2");
    release();
    const [a, b] = await Promise.all([older, newer]);
    // Whichever URL each caller got, it was not revoked under it.
    expect(revoked).not.toContain(a);
    expect(revoked).not.toContain(b);
  });

  it("gives each caller its version, and keeps the newest", async () => {
    const { images } = cache();
    const [a, b] = await Promise.all([images.get("a.png", "v1"), images.get("a.png", "v2")]);
    expect(a).not.toBe(b);
    expect(images.cached("a.png", "v2")).toBe(b);
  });

  it("joins a read of the same version under way", async () => {
    const { images, reads } = cache();
    const first = images.get("a.png", "v1");
    void images.get("a.png", "v2");
    const again = images.get("a.png", "v1");
    const [a, b] = await Promise.all([first, again]);
    expect(b).toBe(a);
    expect(reads).toHaveLength(2);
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

  it("keeps an older read that succeeds while a newer one fails", async () => {
    const fail = new Set<string>();
    const { images } = cache(fail);
    await images.get("a.png", "v1");
    const v2 = images.get("a.png", "v2");
    fail.add("a.png");
    const v3 = images.get("a.png", "v3");
    const [second] = await Promise.allSettled([v2, v3]);
    expect(second.status).toBe("fulfilled");
    expect(images.cached("a.png", "v2")).toBe((second as PromiseFulfilledResult<string>).value);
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
