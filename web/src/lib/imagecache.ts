// The images of the workspace that Markdown shows, read once per version of
// their file and kept as object URLs for the life of the page. A message or
// a preview mounted again, or an image cited twice, reuses the same URL; a
// file that changed is read again and its old URL released.

import { imageType } from "./markdown";

interface Entry {
  version: string;
  /** The URL of this version, once read. */
  url?: string;
  /** The URL images show until this version is read: released then. */
  shown?: string;
  promise: Promise<string>;
}

export class ImageCache {
  readonly #read: (path: string) => Promise<Uint8Array>;
  readonly #entries = new Map<string, Entry>();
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
    const entry = this.#entries.get(path);
    return entry?.version === version ? entry.url : undefined;
  }

  /** The URL of a version of an image, read the first time it is asked for. */
  get(path: string, version: string): Promise<string> {
    const entry = this.#entries.get(path);
    if (entry?.version === version) return entry.promise;

    // The URL images show stays valid until a newer version is ready, and
    // only then is released: a read that fails or is overtaken leaves it.
    const next: Entry = { version, shown: entry?.url ?? entry?.shown, promise: Promise.resolve("") };
    next.promise = this.#read(path).then(
      (bytes) => {
        const url = this.#createURL(new Blob([bytes as BlobPart], { type: imageType(path) ?? "" }));
        const current = this.#entries.get(path);
        // A newer version was asked for meanwhile: this one is not kept,
        // and its caller gets the newer one.
        if (current !== next) {
          this.#revokeURL(url);
          if (current) return current.promise;
          throw new Error(`${path}: no longer read`);
        }
        next.url = url;
        if (next.shown) this.#revokeURL(next.shown);
        next.shown = undefined;
        return url;
      },
      (err: unknown) => {
        // The URL shown before stays, under its own version; this version
        // is read again next time: the file may come.
        if (this.#entries.get(path) === next) {
          if (next.shown && entry) this.#entries.set(path, { version: entry.version, url: next.shown, promise: Promise.resolve(next.shown) });
          else this.#entries.delete(path);
        }
        throw err;
      },
    );
    this.#entries.set(path, next);
    return next.promise;
  }
}
