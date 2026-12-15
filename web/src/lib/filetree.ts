// What the file explorer shows of the tree: the folders the user unfolded,
// and the hidden files, whose name starts with a dot, only when asked.

/** A row of the tree, as the controller lists them, parents first. */
export interface TreeRow {
  path: string;
  dir: boolean;
}

/** Whether a name of the path starts with a dot. */
export function isHidden(path: string): boolean {
  return path.split("/").some((name) => name.startsWith("."));
}

/** The folders that hold a path, the outermost first: a/b/c gives a, a/b. */
export function ancestors(path: string): string[] {
  const names = path.split("/");
  return names.slice(0, -1).map((_, i) => names.slice(0, i + 1).join("/"));
}

/**
 * The rows the explorer shows: those whose folders are all unfolded, and
 * not hidden unless showHidden. The path of reveal, the open file, is
 * shown whatever its folders and its name, so that the file in the editor
 * is always in the list.
 */
export function visibleRows<T extends TreeRow>(rows: T[], expanded: ReadonlySet<string>, showHidden: boolean, reveal: string | null = null): T[] {
  const revealed = new Set(reveal ? [...ancestors(reveal), reveal] : []);
  return rows.filter((row) => {
    if (revealed.has(row.path)) return true;
    if (!showHidden && isHidden(row.path)) return false;
    return ancestors(row.path).every((dir) => expanded.has(dir) || revealed.has(dir));
  });
}

/** What the explorer remembers of a workspace, in this browser. */
export interface TreeState {
  expanded: string[];
  showHidden: boolean;
}

const key = (workspace: string) => `lightness:files:${workspace}`;

/**
 * The storage of the page, or null: reading the property itself throws in
 * a page whose cookies are blocked or whose origin is opaque.
 */
function pageStorage(): Storage | null {
  try {
    return globalThis.localStorage ?? null;
  } catch {
    return null;
  }
}

export function loadTreeState(workspace: string, storage: Pick<Storage, "getItem"> | null = pageStorage()): TreeState {
  try {
    const parsed = JSON.parse(storage?.getItem(key(workspace)) ?? "null");
    if (parsed && Array.isArray(parsed.expanded)) {
      return { expanded: parsed.expanded.filter((p: unknown) => typeof p === "string"), showHidden: parsed.showHidden === true };
    }
  } catch {
    // A value another version wrote: start over.
  }
  return { expanded: [], showHidden: false };
}

export function saveTreeState(workspace: string, state: TreeState, storage: Pick<Storage, "setItem"> | null = pageStorage()) {
  try {
    storage?.setItem(key(workspace), JSON.stringify(state));
  } catch {
    // A full or refused storage: the explorer forgets, nothing more.
  }
}
