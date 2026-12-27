// Conversions between the manifest of the server, whose paths are relative
// to the workspace root, and the snapshot of the shell, where the workspace
// lives under /home/user. Only that directory is published: /tmp and the
// rest of the shell stay in the browser.

import type { Manifest } from "./types";

export const HOME = "/home/user";

/** The shell path of a workspace path. */
export function toShell(relative: string): string {
  return relative === "" ? HOME : `${HOME}/${relative}`;
}

/** The workspace path of a shell path, or null when it is not published. */
export function toWorkspace(path: string): string | null {
  if (!path.startsWith(HOME + "/")) return null;
  const relative = path.slice(HOME.length + 1);
  return relative === "" ? null : relative;
}

/** Checks a path typed by the user: relative, clean, inside the workspace. */
export function checkPath(input: string): string | null {
  const path = input.trim().replace(/^\.\/+/, "").replace(/\/+$/, "");
  if (!path || path.startsWith("/")) return null;
  for (const segment of path.split("/")) {
    if (segment === "" || segment === "." || segment === ".." || /[\u0000-\u001f\u007f\\]/.test(segment)) return null;
  }
  return path;
}

export const DEFAULT_FILE_MODE = 0o644;
export const DEFAULT_DIR_MODE = 0o755;

/** One entry of a shell snapshot, as hardness describes it. */
export interface ShellEntry {
  path: string;
  is_dir?: boolean;
  /** Content in base64. */
  data?: string;
  mod_time?: string;
  mode?: number;
}

export interface ShellSnapshot {
  cwd: string;
  entries: ShellEntry[];
}

export function decodeBase64(text: string | undefined): Uint8Array {
  const binary = atob(text ?? "");
  const bytes = new Uint8Array(binary.length);
  for (let i = 0; i < binary.length; i++) bytes[i] = binary.charCodeAt(i);
  return bytes;
}

export function encodeBase64(bytes: Uint8Array): string {
  let binary = "";
  for (let off = 0; off < bytes.length; off += 0x8000) {
    binary += String.fromCharCode(...bytes.subarray(off, off + 0x8000));
  }
  return btoa(binary);
}

export async function sha256(bytes: Uint8Array): Promise<string> {
  const digest = await crypto.subtle.digest("SHA-256", bytes as BufferSource);
  return Array.from(new Uint8Array(digest), (b) => b.toString(16).padStart(2, "0")).join("");
}

/**
 * The snapshot that puts the files of a manifest in the shell. fetchBlob
 * returns the content of a digest; each digest is fetched once.
 */
export async function manifestToSnapshot(
  manifest: Manifest,
  cwd: string,
  fetchBlob: (sha: string) => Promise<Uint8Array>,
  onProgress?: (done: number, total: number) => void,
): Promise<ShellSnapshot> {
  // A manifest may leave out the directories its paths imply. The shell
  // creates them, so the snapshot names them too: the copy of the files the
  // page keeps must match what the shell holds.
  const all = new Set(Object.keys(manifest));
  for (const relative of Object.keys(manifest)) {
    for (let slash = relative.lastIndexOf("/"); slash > 0; slash = relative.lastIndexOf("/", slash - 1)) {
      all.add(relative.slice(0, slash));
    }
  }
  const paths = [...all].sort();
  const contents = new Map<string, Promise<string>>();
  const entries: ShellEntry[] = [{ path: HOME, is_dir: true }];

  for (const relative of paths) {
    const entry = manifest[relative] ?? { dir: true };
    const path = toShell(relative);
    if (entry.dir) {
      entries.push({ path, is_dir: true, ...(entry.mode ? { mode: entry.mode } : {}) });
      continue;
    }
    const sha = entry.sha256 ?? "";
    if (!contents.has(sha)) contents.set(sha, fetchBlob(sha).then(encodeBase64));
    entries.push({ path, data: "", ...(entry.mode ? { mode: entry.mode } : {}) });
  }

  // Two files of the same content are one download.
  let done = 0;
  onProgress?.(0, contents.size);
  for (const content of contents.values()) {
    // A failure is for the wait below.
    content.then(
      () => onProgress?.(++done, contents.size),
      () => {},
    );
  }

  // The downloads run side by side, the entries keep their order.
  await Promise.all(
    entries.map(async (entry, i) => {
      if (entry.is_dir || i === 0) return;
      const relative = toWorkspace(entry.path)!;
      entry.data = await contents.get(manifest[relative].sha256 ?? "")!;
    }),
  );

  return { cwd: cwd && (cwd === HOME || cwd.startsWith(HOME + "/")) ? cwd : HOME, entries };
}

/** A file or directory of the workspace as the shell holds it. */
export interface LocalEntry {
  dir: boolean;
  sha256?: string;
  size?: number;
  mode?: number;
}

export type LocalTree = Map<string, LocalEntry>;

// Digests are computed once per entry: hardness replaces an entry object
// whenever its file changes.
const digests = new WeakMap<ShellEntry, Promise<{ sha: string; size: number }>>();

function digestOf(entry: ShellEntry): Promise<{ sha: string; size: number }> {
  let digest = digests.get(entry);
  if (!digest) {
    const bytes = decodeBase64(entry.data);
    digest = sha256(bytes).then((sha) => ({ sha, size: bytes.length }));
    digests.set(entry, digest);
  }
  return digest;
}

/** The workspace part of a shell snapshot, keyed by workspace path. */
export async function localTree(snapshot: ShellSnapshot): Promise<LocalTree> {
  const tree: LocalTree = new Map();
  await Promise.all(
    snapshot.entries.map(async (entry) => {
      const relative = toWorkspace(entry.path);
      if (relative === null) return;
      if (entry.is_dir) {
        tree.set(relative, { dir: true, mode: entry.mode });
        return;
      }
      const { sha, size } = await digestOf(entry);
      tree.set(relative, { dir: false, sha256: sha, size, mode: entry.mode });
    }),
  );
  return tree;
}

/** The bytes of a file of a snapshot, by workspace path. */
export function contentOf(snapshot: ShellSnapshot, relative: string): Uint8Array | null {
  const path = toShell(relative);
  const entry = snapshot.entries.find((e) => e.path === path && !e.is_dir);
  return entry ? decodeBase64(entry.data) : null;
}
