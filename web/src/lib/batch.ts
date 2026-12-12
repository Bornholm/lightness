// Construction of a batch: what differs between the published manifest and
// the files of the shell, with, for each path, who changed it and which
// version it had read. The server checks those versions against the base
// revision (WAR-02), so they must be the ones the guard of the module saw.

import { DEFAULT_DIR_MODE, DEFAULT_FILE_MODE, toShell, type LocalTree } from "./files";
import type { FileEntry, Manifest, Mutation, Origin, Removal, Upsert } from "./types";

export interface Changes {
  removed: Removal[];
  upserts: Upsert[];
  /** Digests the server does not hold yet: they must be uploaded first. */
  blobs: string[];
  /** Shell paths whose mutations this batch accounts for. */
  accounted: string[];
}

const needsRead = (origin: Origin) => origin === "agent" || origin === "plugin";

function fileMode(entry: { mode?: number; dir?: boolean }): number {
  const mode = (entry.mode ?? 0) & 0o777;
  return mode || (entry.dir ? DEFAULT_DIR_MODE : DEFAULT_FILE_MODE);
}

/** The manifest with the directories its paths imply. */
function serverTree(manifest: Manifest): Map<string, FileEntry> {
  const tree = new Map<string, FileEntry>(Object.entries(manifest));
  for (const path of Object.keys(manifest)) {
    let slash = path.lastIndexOf("/");
    while (slash > 0) {
      const parent = path.slice(0, slash);
      if (!tree.has(parent)) tree.set(parent, { dir: true });
      slash = parent.lastIndexOf("/");
    }
  }
  return tree;
}

const isBelow = (path: string, root: string) => path === root || path.startsWith(root + "/");

/**
 * The changes that turn manifest into local. mutations come from war_take,
 * keyed by shell path. A path changed without a recorded mutation is
 * attributed to the agent, the origin with the fewest rights: the server
 * then refuses it rather than let an unread overwrite through. Directories
 * carry no version; fallback names who created or removed them.
 */
export function diff(manifest: Manifest, local: LocalTree, mutations: Map<string, Mutation>, fallback: Origin): Changes {
  const server = serverTree(manifest);
  const known = new Set(Object.values(manifest).map((e) => e.sha256).filter(Boolean) as string[]);
  const mutationOf = (relative: string) => mutations.get(toShell(relative));

  // Removals: what the server has and the shell no longer has, or has as
  // another kind of entry.
  const gone = [...server.keys()]
    .filter((path) => {
      const mine = local.get(path);
      return !mine || mine.dir !== !!server.get(path)!.dir;
    })
    .sort();
  const tops = gone.filter((path) => !gone.some((other) => other !== path && isBelow(path, other)));

  const removed: Removal[] = [];
  for (const top of tops) {
    const files = Object.keys(manifest)
      .filter((path) => isBelow(path, top) && !manifest[path].dir)
      .sort();
    const strict: Removal = { path: top, origin: fallback };
    const versions: Record<string, string> = {};
    let strictFiles = 0;

    for (const file of files) {
      const mutation = mutationOf(file);
      const origin = mutation?.origin ?? "agent";
      if (!needsRead(origin)) {
        // A file the user removed goes on its own, ahead of the rest:
        // nothing is asked of it.
        if (file !== top) removed.push({ path: file, origin });
        else strict.origin = origin;
        continue;
      }
      strictFiles++;
      strict.origin = origin;
      if (mutation?.read_version) versions[file] = mutation.read_version;
    }

    if (files.length === 0) {
      const mutation = mutationOf(top);
      if (mutation) strict.origin = mutation.origin;
    } else if (strictFiles === 0 && files[0] !== top) {
      strict.origin = "human";
    }
    if (Object.keys(versions).length > 0) strict.read_versions = versions;
    removed.push(strict);
  }

  const removedSet = (path: string) => tops.some((top) => isBelow(path, top));

  // Upserts: what the shell has that the server lacks or holds otherwise.
  const upserts: Upsert[] = [];
  const blobs = new Set<string>();

  for (const path of [...local.keys()].sort()) {
    const mine = local.get(path)!;
    const theirs = removedSet(path) ? undefined : server.get(path);

    if (mine.dir) {
      if (theirs?.dir) continue;
      const mutation = mutationOf(path);
      upserts.push({ path, dir: true, mode: fileMode(mine), origin: mutation?.origin ?? fallback });
      continue;
    }

    if (theirs && !theirs.dir && theirs.sha256 === mine.sha256 && fileMode(theirs) === fileMode(mine)) continue;

    const mutation = mutationOf(path);
    const origin = mutation?.origin ?? "agent";
    const upsert: Upsert = { path, sha256: mine.sha256, size: mine.size ?? 0, mode: fileMode(mine), origin };
    if (needsRead(origin) && mutation?.read_version) upsert.read_version = mutation.read_version;
    upserts.push(upsert);
    if (!known.has(mine.sha256!)) blobs.add(mine.sha256!);
  }

  // Every mutation is settled by this batch, those that left nothing to
  // publish too: a file written back to what it was.
  return { removed, upserts, blobs: [...blobs], accounted: [...mutations.keys()] };
}

export function isEmpty(changes: Pick<Changes, "removed" | "upserts">): boolean {
  return changes.removed.length === 0 && changes.upserts.length === 0;
}

/** The manifest a batch produces, as the server computes it. */
export function applyBatch(base: Manifest, changes: Pick<Changes, "removed" | "upserts">): Manifest {
  const next: Manifest = { ...base };
  for (const removal of changes.removed) {
    for (const path of Object.keys(next)) {
      if (isBelow(path, removal.path)) delete next[path];
    }
  }
  for (const upsert of changes.upserts) {
    next[upsert.path] = upsert.dir
      ? { dir: true, ...(upsert.mode ? { mode: upsert.mode } : {}) }
      : { sha256: upsert.sha256, size: upsert.size, ...(upsert.mode ? { mode: upsert.mode } : {}) };
  }
  return next;
}
