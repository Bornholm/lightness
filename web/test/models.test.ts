import { describe, expect, it } from "vitest";
import { filterModels, modelText } from "../src/lib/models";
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
