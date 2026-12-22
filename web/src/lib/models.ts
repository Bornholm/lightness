import type { CatalogEntry } from "./types";

/** What follows the name of a model in a list: its provider, and whose account it uses. */
export function modelDetail(m: CatalogEntry): string {
  const account = m.auth_mode === "user_token" ? (m.linked ? " (mon compte)" : " (compte à relier)") : "";
  return `${m.provider_name}${account}`;
}

/** The text of a model in a list, as the picker shows it. */
export function modelText(m: CatalogEntry): string {
  return `${m.label} · ${modelDetail(m)}`;
}

/**
 * Lower case, without accents: « Modèle » matches « modele ». The server
 * field, internal/http/assets/typeahead.js, keeps a copy of this rule.
 */
export function fold(text: string): string {
  return text.normalize("NFD").replace(/[̀-ͯ]/g, "").toLowerCase();
}

/**
 * The models whose name, provider or identifier holds every word of the
 * query, in their order. An empty query keeps them all.
 */
export function filterModels(models: CatalogEntry[], query: string): CatalogEntry[] {
  const words = fold(query).split(/\s+/).filter(Boolean);
  if (words.length === 0) return models;
  return models.filter((m) => {
    const text = fold(`${m.label} ${m.provider_name} ${m.id}`);
    return words.every((w) => text.includes(w));
  });
}
