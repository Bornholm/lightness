// The images of the workspace that Markdown shows, read once per version of
// their file and kept as object URLs for the life of the page. A message or
// a preview mounted again, or an image cited twice, reuses the same URL; a
// file that changed is read again. A URL is released once no image holds
// it and a newer version replaced it.

import { imageType } from "./markdown";

interface Slot {
  /** The last version read, and its URL. A failed read leaves it. */
  settled?: { version: string; url: string; seq: number };
  /** The reads under way, by version: a second caller joins the first. */
  pending: Map<string, Pending>;
}

interface Pending {
  promise: Promise<string>;
  seq: number;
  /** How many callers wait: each gets the URL already held for it. */
  waiters: number;
}

export class ImageCache {
  readonly #read: (path: string) => Promise<Uint8Array>;
  readonly #slots = new Map<string, Slot>();
  /** Orders the reads: a later one is of a newer version. */
  #seq = 0;
  /** How many images show each URL. */
  readonly #holds = new Map<string, number>();
  readonly #createURL: (blob: Blob) => string;
  readonly #revokeURL: (url: string) => void;

  constructor(
    read: (path: string) => Promise<Uint8Array>,
    createURL: (blob: Blob) => string = (blob) => URL.createObjectURL(blob),
    revokeURL: (url: string) => void = (url) => URL.revokeObjectURL(url),
  ) {
    this.#read = read;
    this.#createURL = createURL;
    this.#revokeURL = revokeURL;
  }

  /** An image shows a URL: it stays valid until released. */
  hold(url: string): void {
    this.#holds.set(url, (this.#holds.get(url) ?? 0) + 1);
  }

  /** An image no longer shows a URL. */
  release(url: string): void {
    const n = (this.#holds.get(url) ?? 0) - 1;
    if (n > 0) {
      this.#holds.set(url, n);
      return;
    }
    this.#holds.delete(url);
    for (const slot of this.#slots.values()) if (slot.settled?.url === url) return;
    this.#revokeURL(url);
  }

  /** Releases a URL the cache no longer keeps, unless an image shows it. */
  #drop(url: string): void {
    if (!this.#holds.has(url)) this.#revokeURL(url);
  }

  /** The URL of a version already read, if any. */
  cached(path: string, version: string): string | undefined {
    const settled = this.#slots.get(path)?.settled;
    return settled?.version === version ? settled.url : undefined;
  }

  /**
   * The URL of a version of an image, read the first time it is asked for.
   * The URL comes held for the caller, who releases it: nothing can revoke
   * it between its reading and its showing.
   */
  get(path: string, version: string): Promise<string> {
    let slot = this.#slots.get(path);
    if (!slot) this.#slots.set(path, (slot = { pending: new Map() }));
    if (slot.settled?.version === version) {
      this.hold(slot.settled.url);
      return Promise.resolve(slot.settled.url);
    }
    const joined = slot.pending.get(version);
    if (joined) {
      joined.waiters++;
      return joined.promise;
    }

    const own = slot;
    const pending: Pending = { promise: Promise.resolve(""), seq: ++this.#seq, waiters: 1 };
    const handOver = (url: string) => {
      for (let i = 0; i < pending.waiters; i++) this.hold(url);
      return url;
    };
    pending.promise = this.#read(path).then(
      (bytes) => {
        own.pending.delete(version);
        const url = this.#createURL(new Blob([bytes as BlobPart], { type: imageType(path) ?? "" }));
        // A newer version read already, or this same version: the URL
        // given out stays, this one goes.
        if (own.settled && (own.settled.seq > pending.seq || own.settled.version === version)) {
          this.#revokeURL(url);
          return handOver(own.settled.url);
        }
        // Kept, whatever becomes of a newer read under way: it replaces
        // this one only if it succeeds. The URL shown before is released
        // only now that this one is ready.
        if (own.settled) this.#drop(own.settled.url);
        own.settled = { version, url, seq: pending.seq };
        return handOver(url);
      },
      (err: unknown) => {
        // The version read before stays; this one is read again next time.
        own.pending.delete(version);
        throw err;
      },
    );
    slot.pending.set(version, pending);
    return pending.promise;
  }
}
