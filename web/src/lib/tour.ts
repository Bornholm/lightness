// The tour of the workspace: what it says, and where its bubble goes. No DOM
// here, for the tests.

/** The part of the workspace a stop needs on screen. */
export type TourView = "chat" | "files" | "terminal";

export interface TourStop {
  /** The element marked data-tour with this name. */
  anchor: string;
  /** Shown before the stop. Without one the page stays as it is. */
  view?: TourView;
  title: string;
  text: string;
  /** Said instead of text in the narrow view, which has tabs. */
  narrowText?: string;
}

export const TOUR: TourStop[] = [
  {
    anchor: "message",
    view: "chat",
    title: "Parlez à l'agent ici",
    text: "Dites-lui ce que vous voulez obtenir, puis appuyez sur Entrée. Il lit et modifie les fichiers du workspace, et lance des commandes quand il en a besoin.",
  },
  {
    anchor: "model",
    view: "chat",
    title: "Le modèle qui vous répond",
    text: "Cliquez sur son nom pour en prendre un autre, et tapez quelques lettres pour filtrer la liste. Le changement vaut à partir du prochain message.",
  },
  {
    anchor: "files",
    view: "files",
    title: "Vos fichiers",
    text: "Ce que l'agent écrit apparaît dans cette liste. Cliquez sur un nom pour ouvrir le fichier. Pour ajouter les vôtres, cliquez sur + puis sur Importer.",
  },
  {
    anchor: "terminal",
    view: "terminal",
    title: "Le terminal",
    text: "Vous y tapez vos propres commandes, sur les mêmes fichiers que l'agent. Cliquez sur son titre pour le replier.",
    narrowText: "Vous y tapez vos propres commandes, sur les mêmes fichiers que l'agent.",
  },
  {
    anchor: "views",
    title: "Afficher ou masquer",
    text: "Chaque bouton affiche ou masque une partie du workspace. La flèche, en haut à gauche, vous ramène à la liste de vos workspaces.",
    narrowText: "Un onglet par partie du workspace. Pour revoir cette visite, ouvrez le menu en haut à droite.",
  },
];

/**
 * The next stop from an index in a direction, among those that can be shown,
 * or null past either end.
 */
export function nextStop(from: number, step: 1 | -1, shown: (index: number) => boolean, count = TOUR.length): number | null {
  for (let i = from + step; i >= 0 && i < count; i += step) if (shown(i)) return i;
  return null;
}

export interface Box {
  left: number;
  top: number;
  width: number;
  height: number;
}

const GAP = 10;
const EDGE = 8;

const clamp = (value: number, min: number, max: number) => Math.max(min, Math.min(value, Math.max(min, max)));

/**
 * Where the bubble goes, in pixels of the window: above what it speaks of,
 * else below, right or left, where it fits whole. When it fits nowhere, it
 * goes over the element, at its bottom. It never leaves the window.
 */
export function placeBubble(anchor: Box, bubble: { width: number; height: number }, view: { width: number; height: number }): { left: number; top: number } {
  const maxLeft = view.width - bubble.width - EDGE;
  const maxTop = view.height - bubble.height - EDGE;
  const alongX = clamp(anchor.left, EDGE, maxLeft);
  const alongY = clamp(anchor.top, EDGE, maxTop);
  const right = anchor.left + anchor.width;
  const bottom = anchor.top + anchor.height;

  if (anchor.top - GAP - bubble.height >= EDGE) return { left: alongX, top: anchor.top - GAP - bubble.height };
  if (bottom + GAP <= maxTop) return { left: alongX, top: bottom + GAP };
  if (right + GAP <= maxLeft) return { left: right + GAP, top: alongY };
  if (anchor.left - GAP - bubble.width >= EDGE) return { left: anchor.left - GAP - bubble.width, top: alongY };
  return { left: alongX, top: clamp(bottom - GAP - bubble.height, EDGE, maxTop) };
}
