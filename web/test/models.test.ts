import { describe, expect, it } from "vitest";
import { editsText, filterModels, modelText } from "../src/lib/models";
import type { CatalogEntry } from "../src/lib/types";

const entry = (id: string, label: string, provider: string, extra: Partial<CatalogEntry> = {}): CatalogEntry => ({
  id,
  label,
  provider_id: provider,
  provider_name: provider,
  auth_mode: "shared",
  linked: false,
  context_window: 0,
  ...extra,
});

const models = [
  entry("mistral-large", "Mistral Large", "Xolo"),
  entry("gpt-4o", "GPT-4o", "Passerelle"),
  entry("modele-demo", "Modèle de démonstration", "Démo"),
  entry("equipe/rapide", "equipe/rapide", "Passerelle personnelle", { auth_mode: "user_token", linked: true }),
];

describe("filterModels", () => {
  it("keeps every model for an empty query", () => {
    expect(filterModels(models, "  ")).toEqual(models);
  });

  it("matches the name, without case nor accents", () => {
    expect(filterModels(models, "MODELE").map((m) => m.id)).toEqual(["modele-demo"]);
  });

  it("matches the provider and the identifier", () => {
    expect(filterModels(models, "passerelle").map((m) => m.id)).toEqual(["gpt-4o", "equipe/rapide"]);
    expect(filterModels(models, "4o").map((m) => m.id)).toEqual(["gpt-4o"]);
  });

  it("needs every word, in any order", () => {
    expect(filterModels(models, "large xolo").map((m) => m.id)).toEqual(["mistral-large"]);
    expect(filterModels(models, "large passerelle")).toEqual([]);
  });
});

describe("modelText", () => {
  it("says whose account a model uses", () => {
    expect(modelText(models[0]!)).toBe("Mistral Large · Xolo");
    expect(modelText(models[3]!)).toBe("equipe/rapide · Passerelle personnelle (mon compte)");
    expect(modelText({ ...models[3]!, linked: false })).toBe("equipe/rapide · Passerelle personnelle (compte à relier)");
  });
});

describe("editsText", () => {
  const key = (key: string, mods: Partial<Record<"ctrlKey" | "metaKey" | "altKey", boolean>> = {}) =>
    editsText({ key, ctrlKey: false, metaKey: false, altKey: false, ...mods });

  it("tells the keys that write or erase from the others", () => {
    for (const k of ["a", "é", " ", "Dead", "Backspace", "Delete"]) expect(key(k), k).toBe(true);
    for (const k of ["ArrowLeft", "Home", "Enter", "Escape", "Tab", "Shift"]) expect(key(k), k).toBe(false);
  });

  it("leaves the shortcuts out, and keeps AltGr", () => {
    expect(key("c", { ctrlKey: true })).toBe(false);
    expect(key("c", { metaKey: true })).toBe(false);
    expect(key("@", { ctrlKey: true, altKey: true })).toBe(true);
  });
});
