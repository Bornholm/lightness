// Downloads a file ahead of its use and says how far it is.

/**
 * Reads a file of the server to its end, so that the browser has it in its
 * cache when the Worker asks for it. It says how many bytes came, once
 * decoded: the server compresses the file, and the browser counts after that.
 * A failure stays quiet: the Worker downloads the file again and reports it.
 */
export async function warm(url: string, onBytes: (bytes: number) => void): Promise<void> {
  try {
    const response = await fetch(url);
    if (!response.ok || !response.body) return;
    const reader = response.body.getReader();
    for (let bytes = 0; ; ) {
      const { done, value } = await reader.read();
      if (done) return;
      bytes += value.length;
      onBytes(bytes);
    }
  } catch {
    // Said by the start of the shell.
  }
}
