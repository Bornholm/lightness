import type { WorkspaceObjects } from "./types";

/** What the button of the objects says: how many are in use, and whether they narrow the models. */
export function objectsLabel({ kinds, held }: WorkspaceObjects): string {
  const objects = kinds.flatMap((kind) => kind.objects);
  const used = objects.filter((o) => o.used);
  const what = kinds.length === 1 ? kinds[0]!.label : "Ce que l'agent peut consulter";
  const count = objects.length > 0 ? ` : ${used.length} sur ${objects.length}` : "";
  const narrowed = held.length > 0 || used.some((o) => o.restricted);
  return `${what}${count}${narrowed ? ", choix du modèle limité" : ""}`;
}
