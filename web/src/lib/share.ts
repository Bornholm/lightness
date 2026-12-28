// What the dialog of a public link proposes.

const DAYS = [1, 7, 30, 90, 365];

/** The durations to choose from, in days: the usual ones, and the longest allowed. */
export function shareDurations(max: number): number[] {
  return [...DAYS.filter((d) => d < max), max];
}

export function daysLabel(days: number): string {
  return days === 1 ? "1 jour" : `${days} jours`;
}
