// The theme of the interface, as /assets/theme.js set it on the root.

export type Theme = "light" | "dark";

/** The event theme.js sends on the document when the theme changes. */
export const THEME_EVENT = "lightness:theme";

export function currentTheme(): Theme {
  return typeof document !== "undefined" && document.documentElement.dataset.theme === "dark" ? "dark" : "light";
}

/** Calls back on each change of theme. Returns what stops listening. */
export function watchTheme(onChange: (theme: Theme) => void): () => void {
  const listener = () => onChange(currentTheme());
  document.addEventListener(THEME_EVENT, listener);
  return () => document.removeEventListener(THEME_EVENT, listener);
}
