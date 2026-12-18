// What a synchronisation with the folder of the workspace did, said in a
// line for the notice of the page.

import type { SyncResult } from "./types";

export interface SyncNotice {
  kind: "ok" | "warn";
  text: string;
}

const quoted = (paths: string[]) => paths.map((p) => `« ${p} »`).join(", ");

/** The notice of a synchronisation, or null when nothing changed. */
export function syncNotice(result: SyncResult, folder: string, failed: string[] = []): SyncNotice | null {
  const count = result.changes.length - failed.length;
  const conflicts = result.changes.filter((c) => c.conflict_of);
  const skipped = result.skipped ?? [];
  if (!count && !skipped.length && !failed.length) return null;

  const parts: string[] = [];
  if (count) parts.push(count === 1 ? `1 changement est revenu du dossier « ${folder} ».` : `${count} changements sont revenus du dossier « ${folder} ».`);
  for (const conflict of conflicts) {
    parts.push(`« ${conflict.conflict_of} » a changé des deux côtés : la version du dossier est dans « ${conflict.path} ».`);
  }

  if (failed.length === 1) parts.push(`${quoted(failed)} a changé dans le dossier mais n'a pas pu être appliqué ici : il reviendra à la prochaine synchronisation.`);
  else if (failed.length) parts.push(`${quoted(failed)} ont changé dans le dossier mais n'ont pas pu être appliqués ici : ils reviendront à la prochaine synchronisation.`);

  const tooLarge = skipped.filter((s) => s.reason === "too_large").map((s) => s.path);
  if (tooLarge.length === 1) parts.push(`${quoted(tooLarge)} est trop gros pour le workspace et n'est pas revenu.`);
  else if (tooLarge.length) parts.push(`${quoted(tooLarge)} sont trop gros pour le workspace et ne sont pas revenus.`);

  const refused = skipped.filter((s) => s.reason === "name").map((s) => s.path);
  if (refused.length === 1) parts.push(`Le nom ${quoted(refused)} ne convient pas à un workspace : le fichier n'est pas revenu.`);
  else if (refused.length) parts.push(`Les noms ${quoted(refused)} ne conviennent pas à un workspace : ces fichiers ne sont pas revenus.`);

  const unreadable = skipped.filter((s) => s.reason === "unreadable").map((s) => s.path);
  if (unreadable.length === 1) parts.push(`${quoted(unreadable)} n'a pas pu être lu dans le dossier : la prochaine synchronisation réessaiera.`);
  else if (unreadable.length) parts.push(`${quoted(unreadable)} n'ont pas pu être lus dans le dossier : la prochaine synchronisation réessaiera.`);

  const clashing = skipped.filter((s) => s.reason === "kind").map((s) => s.path);
  if (clashing.length === 1) parts.push(`${quoted(clashing)} est un fichier dans le dossier mais un dossier ici, ou l'inverse : il n'est pas revenu.`);
  else if (clashing.length) parts.push(`${quoted(clashing)} sont des fichiers dans le dossier mais des dossiers ici, ou l'inverse : ils ne sont pas revenus.`);

  return { kind: conflicts.length || skipped.length || failed.length ? "warn" : "ok", text: parts.join(" ") };
}
