// The WebAssembly modules an administrator added to the shell as commands.
// The page fetches and compiles them before it starts the shell, and hands
// over the compiled modules: one that does not load is left out, where a
// module the shell could not fetch would keep it from starting. A restart
// of the shell reuses them without the network.

export interface ShellModule {
  name: string;
  description: string;
  /** Digest of the code, the address the page fetches it by. */
  sha256: string;
}

export interface LoadedModules {
  modules: Record<string, { description?: string; source: WebAssembly.Module }>;
  /** Names of the modules that could not be loaded. */
  failed: string[];
}

export type ModuleFetcher = (url: string) => Promise<Response>;

const sameOrigin: ModuleFetcher = (url) => fetch(url, { credentials: "same-origin" });

async function compile(response: Response): Promise<WebAssembly.Module> {
  if (!response.ok) throw new Error(`HTTP ${response.status}`);
  return await WebAssembly.compile(await response.arrayBuffer());
}

export async function loadShellModules(list: ShellModule[] | null | undefined, fetcher: ModuleFetcher = sameOrigin): Promise<LoadedModules> {
  const loaded: LoadedModules = { modules: {}, failed: [] };
  const results = await Promise.allSettled((list ?? []).map(async (m) => compile(await fetcher(`/api/shell-modules/${encodeURIComponent(m.sha256)}`))));
  results.forEach((result, i) => {
    const m = list![i]!;
    if (result.status === "fulfilled") loaded.modules[m.name] = { description: m.description || undefined, source: result.value };
    else loaded.failed.push(m.name);
  });
  return loaded;
}
