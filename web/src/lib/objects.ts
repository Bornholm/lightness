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

/**
 * What to say when a choice changed the model of the workspace. reader is the
 * restricted object just turned on, "" when the rest of the conversation is
 * what bars the former model.
 */
export function modelNotice(label: string | undefined, left: number, reader: string): { kind: "info" | "warn"; text: string; pickModel?: boolean } {
  const what = reader ? `« ${reader} »` : "tout ce que la conversation utilise";
  if (label) return { kind: "info", text: `Le modèle est maintenant « ${label} » : c'est le seul qui peut lire ${what}.` };
  if (left === 0) return { kind: "warn", text: `Aucun de vos modèles ne peut lire ${what}. Désactivez un autre élément, ou tapez /reset pour que l'agent reparte de zéro.` };
  return { kind: "warn", text: `Le modèle choisi ne peut pas lire ${what}. Choisissez-en un dans la liste.`, pickModel: true };
}
