// The WebAssembly modules an administrator added to the shell as commands,
// and the tools of hardness (unzip, tar, gzip, file, od, xxd...). The shell
// knows their names from the start; their code is fetched and compiled when
// a script first runs one, so that opening a workspace downloads none. The
// base of a module, the files it reads, such as the library of Python, is
// fetched and unpacked into the shell before the first script that names
// the module: a session that never runs Python never downloads its 22 MB.
// So are the collections a module reads, one base each.
// A restart of the shell keeps what it compiled and unpacked.
// The code of a module comes into the cache of the browser before the
// script too: hardness counts the timeout of a script from when it sends
// the call, and fetching a module of 28 MB over a phone would take it.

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
  /**
   * The collections of the instance the module reads, such as the
   * configurations of amatl: each one is a base of its own, mounted below
   * path.
   */
  collections?: { key: string; path: string; sha256: string; url: string }[];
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
  const codes: Record<string, string> = {};
  for (const m of list ?? []) {
    modules[m.name] = { description: m.description || undefined, source: url(m.sha256), lazy: true };
    codes[m.name] = url(m.sha256);
    if (m.base_path && m.base_sha256) bases.push({ name: m.name, label: `« ${m.name} »`, path: m.base_path, url: url(m.base_sha256) });
    for (const c of m.collections ?? []) {
      bases.push({ name: m.name, label: `« ${m.name} », collection « ${c.key} »`, path: c.path, url: moduleURL(c.url, origin) });
    }
  }
  return { modules, bases: new ModuleBases(bases, fetcher, codes) };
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
  /** The module that reads the base. */
  name: string;
  /** How a failure names the base. */
  label: string;
  path: string;
  url: string;
}

/** Unpacks an archive below path in the base of the shell. */
export type AddBase = (path: string, source: ArrayBuffer) => Promise<void>;

/**
 * The bases not yet in the shell, by module. Each is fetched once, the first
 * time a script names its module; a base that fails to load is tried again
 * by the next script that names it.
 */
export class ModuleBases {
  #waiting = new Map<string, PendingBase[]>();
  /** The address of the code of each module not in the cache yet. */
  #codes = new Map<string, string>();
  #fetcher: ModuleFetcher;

  constructor(bases: PendingBase[], fetcher: ModuleFetcher = sameOrigin, codes: Record<string, string> = {}) {
    for (const base of bases) this.#waiting.set(base.name, [...(this.#waiting.get(base.name) ?? []), base]);
    for (const [name, url] of Object.entries(codes)) this.#codes.set(name, url);
    this.#fetcher = fetcher;
  }

  /** The modules with a base not in the shell yet. */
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
    const [failed] = await Promise.all([this.load(this.waiting.filter((name) => mentions(script, name)), add, signal), this.#warm(script, signal)]);
    if (failed.length) throw new Error(`${unloaded(failed)} : le script n'a pas été lancé. Réessayez.`);
  }

  /**
   * Brings the code of the modules the script names into the cache of the
   * browser, where the shell then finds it: the timeout of the script
   * counts only its compilation and its run. A failure is left to the
   * shell, which fetches the code itself and says why it could not.
   */
  async #warm(script: string, signal?: AbortSignal): Promise<void> {
    const named = [...this.#codes].filter(([name]) => mentions(script, name));
    await Promise.allSettled(
      named.map(async ([name, url]) => {
        const response = await this.#fetcher(url, signal);
        if (!response.ok) return;
        // Read to the end, so that the cache keeps it, without holding it.
        if (response.body) await response.body.pipeTo(new WritableStream(), { signal });
        else await response.arrayBuffer();
        this.#codes.delete(name);
      }),
    );
    signal?.throwIfAborted();
  }

  /**
   * Adds to the shell the bases of the named modules still waiting, and
   * returns those that failed, each with its reason. The archives download
   * together and go into the shell one after the other. Throws the reason
   * of signal once it is aborted.
   */
  async load(names: string[], add: AddBase, signal?: AbortSignal): Promise<string[]> {
    const wanted = names.flatMap((name) => this.#waiting.get(name) ?? []);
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
        failed.push(`${base.label} (${reason(archive.reason)})`);
        continue;
      }
      try {
        await add(base.path, archive.value);
        this.#done(base);
      } catch (err) {
        failed.push(`${base.label} (${reason(err)})`);
      }
      signal?.throwIfAborted();
    }
    return failed;
  }

  /** Forgets a base now in the shell, and its module once none waits. */
  #done(base: PendingBase) {
    const rest = (this.#waiting.get(base.name) ?? []).filter((other) => other !== base);
    if (rest.length) this.#waiting.set(base.name, rest);
    else this.#waiting.delete(base.name);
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
