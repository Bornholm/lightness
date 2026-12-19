// The WebAssembly modules an administrator added to the shell as commands,
// and the tools of hardness (unzip, tar, gzip, file, od, xxd...). The shell
// knows their names from the start; their code is fetched and compiled when
// a script first runs one, so that opening a workspace downloads none. The
// base of a module, the files it reads, such as the library of Python, is
// fetched and unpacked into the shell before the first script that names
// the module: a session that never runs Python never downloads its 22 MB.
// A restart of the shell keeps what it compiled and unpacked.

import { hardnessTools } from "../vendor/hardness/hardness-async.js";

export interface ShellModule {
  name: string;
  description: string;
  /** Digest of the code, the address the page fetches it by. */
  sha256: string;
  /** Where the shell unpacks the base of the module, when it has one. */
  base_path?: string;
  /** Digest of the archive of the base. */
  base_sha256?: string;
}

export interface LoadedModules {
  modules: Record<string, { description?: string; source: string; lazy: true }>;
  /** The bases of the modules, fetched when a script first needs one. */
  bases: ModuleBases;
}

export type ModuleFetcher = (url: string, signal?: AbortSignal) => Promise<Response>;

const sameOrigin: ModuleFetcher = (url, signal) => fetch(url, { credentials: "same-origin", signal });

/**
 * The address of a module, absolute: the Worker resolves a relative one
 * against its own script, and Node against nothing.
 */
export function moduleURL(path: string, origin: string = globalThis.location?.href ?? "http://localhost/"): string {
  return new URL(path, origin).href;
}

/** The modules of the catalogue, as the shell takes them, and their bases. Fetches nothing. */
export function loadShellModules(list: ShellModule[] | null | undefined, fetcher: ModuleFetcher = sameOrigin, origin?: string): LoadedModules {
  const url = (sha: string) => moduleURL(`/api/shell-modules/${encodeURIComponent(sha)}`, origin);
  const modules: LoadedModules["modules"] = {};
  const bases: PendingBase[] = [];
  for (const m of list ?? []) {
    modules[m.name] = { description: m.description || undefined, source: url(m.sha256), lazy: true };
    if (m.base_path && m.base_sha256) bases.push({ name: m.name, path: m.base_path, url: url(m.base_sha256) });
  }
  return { modules, bases: new ModuleBases(bases, fetcher) };
}

/**
 * Whether a script holds a name as a word: the rule by which hardness
 * fetches a module before a script (mentions in hardness.js, which it does
 * not export). The base must come for exactly the scripts the code comes
 * for: a test compares the two on the vendored hardness.
 */
export function mentions(script: string, name: string): boolean {
  const escaped = name.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
  return new RegExp(`(^|[^\\w.-])${escaped}($|[^\\w.-])`).test(script);
}

interface PendingBase {
  name: string;
  path: string;
  url: string;
}

/** Unpacks an archive below path in the base of the shell. */
export type AddBase = (path: string, source: ArrayBuffer) => Promise<void>;

/**
 * The bases not yet in the shell. Each is fetched once, the first time a
 * script names its module; a base that fails to load is tried again by the
 * next script that names it.
 */
export class ModuleBases {
  #waiting: Map<string, PendingBase>;
  #fetcher: ModuleFetcher;

  constructor(bases: PendingBase[], fetcher: ModuleFetcher = sameOrigin) {
    this.#waiting = new Map(bases.map((base) => [base.name, base]));
    this.#fetcher = fetcher;
  }

  /** The modules whose base is not in the shell yet. */
  get waiting(): string[] {
    return [...this.#waiting.keys()];
  }

  /**
   * Adds to the shell the bases of the modules the script names. Throws,
   * naming each module, when one could not be loaded: the module would run
   * without the files it reads, so the script does not run. signal stops
   * the downloads; the bases not added yet stay waiting.
   */
  async prepare(script: string, add: AddBase, signal?: AbortSignal): Promise<void> {
    const failed = await this.load(this.waiting.filter((name) => mentions(script, name)), add, signal);
    if (failed.length) throw new Error(`${unloaded(failed)} : le script n'a pas été lancé. Réessayez.`);
  }

  /**
   * Adds to the shell the bases of the named modules still waiting, and
   * returns those that failed, each with its reason. The archives download
   * together and go into the shell one after the other. Throws the reason
   * of signal once it is aborted.
   */
  async load(names: string[], add: AddBase, signal?: AbortSignal): Promise<string[]> {
    const wanted = names.flatMap((name) => {
      const base = this.#waiting.get(name);
      return base ? [base] : [];
    });
    const archives = await Promise.allSettled(
      wanted.map(async (base) => {
        const response = await this.#fetcher(base.url, signal);
        if (!response.ok) throw new Error(`HTTP ${response.status}`);
        return await response.arrayBuffer();
      }),
    );
    signal?.throwIfAborted();
    const failed: string[] = [];
    const reason = (err: unknown) => (err instanceof Error ? err.message : String(err));
    for (const [i, base] of wanted.entries()) {
      const archive = archives[i]!;
      if (archive.status === "rejected") {
        failed.push(`« ${base.name} » (${reason(archive.reason)})`);
        continue;
      }
      try {
        await add(base.path, archive.value);
        this.#waiting.delete(base.name);
      } catch (err) {
        failed.push(`« ${base.name} » (${reason(err)})`);
      }
      signal?.throwIfAborted();
    }
    return failed;
  }
}

/** Says which modules lack their files, as load returns them. */
export function unloaded(failed: string[]): string {
  return failed.length === 1 ? `Les fichiers du module ${failed[0]} n'ont pas pu être chargés` : `Les fichiers des modules ${failed.join(", ")} n'ont pas pu être chargés`;
}

/**
 * The tools of hardness, as modules the shell fetches from url on first use,
 * all of them from one download: none when the server has no tools.
 */
export function shellTools(url: string | null | undefined, origin?: string): LoadedModules["modules"] {
  if (!url) return {};
  return hardnessTools(moduleURL(url, origin)) as LoadedModules["modules"];
}
