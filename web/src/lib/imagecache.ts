// The images of the workspace that Markdown shows, read once per version of
// their file and kept as object URLs for the life of the page. A message or
// a preview mounted again, or an image cited twice, reuses the same URL; a
// file that changed is read again and its old URL released once the new
// one is ready.

import { imageType } from "./markdown";

interface Slot {
  /** The last version read, and its URL. A failed read leaves it. */
  settled?: { version: string; url: string; seq: number };
  /** The read under way, if any: only the latest one is kept. */
  pending?: { version: string; promise: Promise<string>; seq: number };
}

export class ImageCache {
  readonly #read: (path: string) => Promise<Uint8Array>;
  readonly #slots = new Map<string, Slot>();
  /** Orders the reads: a later one is of a newer version. */
  #seq = 0;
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

  /** The URL of a version already read, if any. */
  cached(path: string, version: string): string | undefined {
    const settled = this.#slots.get(path)?.settled;
    return settled?.version === version ? settled.url : undefined;
  }

  /** The URL of a version of an image, read the first time it is asked for. */
  get(path: string, version: string): Promise<string> {
    let slot = this.#slots.get(path);
    if (!slot) this.#slots.set(path, (slot = {}));
    if (slot.settled?.version === version) return Promise.resolve(slot.settled.url);
    if (slot.pending?.version === version) return slot.pending.promise;

    const own = slot;
    const pending = { version, promise: Promise.resolve(""), seq: ++this.#seq };
    pending.promise = this.#read(path).then(
      (bytes) => {
        const url = this.#createURL(new Blob([bytes as BlobPart], { type: imageType(path) ?? "" }));
        // A newer version read already: this one comes too late.
        if (own.settled && own.settled.seq > pending.seq) {
          this.#revokeURL(url);
          return own.settled.url;
        }
        // Kept, whatever becomes of a newer read under way: it replaces
        // this one only if it succeeds. The URL shown before is released
        // only now that this one is ready.
        if (own.settled) this.#revokeURL(own.settled.url);
        own.settled = { version, url, seq: pending.seq };
        if (own.pending === pending) own.pending = undefined;
        return url;
      },
      (err: unknown) => {
        // The version read before stays; this one is read again next time.
        if (own.pending === pending) own.pending = undefined;
        throw err;
      },
    );
    slot.pending = pending;
    return pending.promise;
  }
}
