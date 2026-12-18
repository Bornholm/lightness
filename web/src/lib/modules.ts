// The WebAssembly modules an administrator added to the shell as commands,
// and the tools of hardness (unzip, tar, gzip, file, od, xxd...). The shell
// knows their names from the start; their code is fetched and compiled when
// a script first runs one, so that opening a workspace downloads none. The
// bases of the modules, the files a module reads, such as the library of
// Python, are fetched before the shell starts: a module whose base does not
// load is left out with it, where a base the shell could not fetch would
// keep it from starting. A restart of the shell reuses what it compiled and
// unpacked without the network.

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

/** An archive the shell unpacks below path, for a module to read. */
export interface ModuleBase {
  path: string;
  source: ArrayBuffer;
}

export interface LoadedModules {
  modules: Record<string, { description?: string; source: string; lazy: true }>;
  /** The bases of the modules loaded. */
  base: ModuleBase[];
  /** Names of the modules that could not be loaded. */
  failed: string[];
}

export type ModuleFetcher = (url: string) => Promise<Response>;

const sameOrigin: ModuleFetcher = (url) => fetch(url, { credentials: "same-origin" });

async function archive(response: Response): Promise<ArrayBuffer> {
  if (!response.ok) throw new Error(`HTTP ${response.status}`);
  return await response.arrayBuffer();
}

/**
 * The address of a module, absolute: the Worker resolves a relative one
 * against its own script, and Node against nothing.
 */
export function moduleURL(path: string, origin: string = globalThis.location?.href ?? "http://localhost/"): string {
  return new URL(path, origin).href;
}

export async function loadShellModules(list: ShellModule[] | null | undefined, fetcher: ModuleFetcher = sameOrigin, origin?: string): Promise<LoadedModules> {
  const loaded: LoadedModules = { modules: {}, base: [], failed: [] };
  const url = (sha: string) => moduleURL(`/api/shell-modules/${encodeURIComponent(sha)}`, origin);
  const results = await Promise.allSettled(
    (list ?? []).map((m) =>
      // A module without the files it reads would fail at each run: it
      // is left out with its base.
      m.base_path && m.base_sha256 ? fetcher(url(m.base_sha256)).then(archive) : Promise.resolve(null),
    ),
  );
  results.forEach((result, i) => {
    const m = list![i]!;
    if (result.status === "rejected") {
      loaded.failed.push(m.name);
      return;
    }
    loaded.modules[m.name] = { description: m.description || undefined, source: url(m.sha256), lazy: true };
    if (result.value) loaded.base.push({ path: m.base_path!, source: result.value });
  });
  return loaded;
}

/**
 * The tools of hardness, as modules the shell fetches from url on first use,
 * all of them from one download: none when the server has no tools.
 */
export function shellTools(url: string | null | undefined, origin?: string): LoadedModules["modules"] {
  if (!url) return {};
  return hardnessTools(moduleURL(url, origin)) as LoadedModules["modules"];
}
