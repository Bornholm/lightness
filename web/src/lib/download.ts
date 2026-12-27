// Downloads a file ahead of its use and says how far it is.

/** A download that brings nothing for this long is given up. */
export const STALL_MS = 10_000;

/**
 * Reads a file of the server to its end, so that the browser has it in its
 * cache when the Worker asks for it. It says how many bytes came, once
 * decoded: the server compresses the file, and the browser counts after that.
 * It returns whether the file came whole. A failure stays quiet: the Worker
 * downloads the file again and reports it. A connection that hangs is a
 * failure too, since the opening of the workspace waits for this one.
 */
export async function warm(url: string, onBytes: (bytes: number) => void, signal?: AbortSignal): Promise<boolean> {
  const stop = new AbortController();
  const give = () => stop.abort();
  signal?.addEventListener("abort", give);
  let stall = setTimeout(give, STALL_MS);
  try {
    // The files of the workspace go first when the connection is slow.
    const response = await fetch(url, { signal: stop.signal, priority: "low" } as RequestInit);
    if (!response.ok || !response.body) return false;
    const reader = response.body.getReader();
    for (let bytes = 0; ; ) {
      const { done, value } = await reader.read();
      if (done) return true;
      clearTimeout(stall);
      stall = setTimeout(give, STALL_MS);
      bytes += value.length;
      onBytes(bytes);
    }
  } catch {
    return false;
  } finally {
    clearTimeout(stall);
    signal?.removeEventListener("abort", give);
  }
}
