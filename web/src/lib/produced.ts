// Files a server tool returned (SRV-06). They live in the tab until the user
// saves one; saving goes through the guard of the module as a plugin, so an
// existing file is replaced only if the agent read its current version
// (write after read, AC-06).

import { toShell } from "./files";
import type { Shell } from "./shell";

export type SaveOutcome = { ok: true } | { ok: false; refused: boolean; message: string };

/** True for the refusal of the guard: the file changed since the agent read it, or was never read. */
export function isGuardRefusal(message: string): boolean {
  return /before changing it|changed since it was read|has not been read/.test(message);
}

/** Writes the bytes of a produced file at a workspace path, as a plugin. */
export async function saveProducedFile(shell: Pick<Shell, "run">, path: string, data: string): Promise<SaveOutcome> {
  try {
    await shell.run({ op: "write_bytes", path: toShell(path), data }, "plugin");
    return { ok: true };
  } catch (err) {
    const message = err instanceof Error ? err.message : String(err);
    const refused = isGuardRefusal(message);
    return {
      ok: false,
      refused,
      message: refused
        ? `Le fichier ${path} existe et l'agent n'en a pas lu la version actuelle : il n'a pas été remplacé. Choisissez un autre chemin, ou demandez à l'agent de le relire.`
        : `Le fichier n'a pas pu être enregistré : ${message}`,
    };
  }
}
