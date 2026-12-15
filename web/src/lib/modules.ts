// The WebAssembly modules an administrator added to the shell as commands.
// The page fetches and compiles them before it starts the shell, and hands
// over the compiled modules and the archives of their bases, the files a
// module reads, such as the library of Python: one that does not load is
// left out, where a
// module the shell could not fetch would keep it from starting. A restart
// of the shell reuses them without the network.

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
  modules: Record<string, { description?: string; source: WebAssembly.Module }>;
  /** The bases of the modules loaded. */
  base: ModuleBase[];
  /** Names of the modules that could not be loaded. */
  failed: string[];
}

export type ModuleFetcher = (url: string) => Promise<Response>;

const sameOrigin: ModuleFetcher = (url) => fetch(url, { credentials: "same-origin" });

async function compile(response: Response): Promise<WebAssembly.Module> {
  if (!response.ok) throw new Error(`HTTP ${response.status}`);
  return await WebAssembly.compile(await response.arrayBuffer());
}

async function archive(response: Response): Promise<ArrayBuffer> {
  if (!response.ok) throw new Error(`HTTP ${response.status}`);
  return await response.arrayBuffer();
}

export async function loadShellModules(list: ShellModule[] | null | undefined, fetcher: ModuleFetcher = sameOrigin): Promise<LoadedModules> {
  const loaded: LoadedModules = { modules: {}, base: [], failed: [] };
  const url = (sha: string) => `/api/shell-modules/${encodeURIComponent(sha)}`;
  const results = await Promise.allSettled(
    (list ?? []).map(async (m) => {
      // A module without the files it reads would fail at each run: it
      // is left out with its base.
      const [source, base] = await Promise.all([
        fetcher(url(m.sha256)).then(compile),
        m.base_path && m.base_sha256 ? fetcher(url(m.base_sha256)).then(archive) : null,
      ]);
      return { source, base };
    }),
  );
  results.forEach((result, i) => {
    const m = list![i]!;
    if (result.status === "rejected") {
      loaded.failed.push(m.name);
      return;
    }
    loaded.modules[m.name] = { description: m.description || undefined, source: result.value.source };
    if (result.value.base) loaded.base.push({ path: m.base_path!, source: result.value.base });
  });
  return loaded;
}
