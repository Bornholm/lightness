import { describe, expect, it } from "vitest";
import { objectsLabel } from "../src/lib/objects";

const choice = (name: string, used: boolean, restricted = false) => ({ id: name, name, used, restricted });

describe("objectsLabel", () => {
  it("counts what is in use", () => {
    expect(objectsLabel({ kinds: [{ label: "Collections", objects: [choice("a", true), choice("b", false, true)] }], held: [] })).toBe("Collections : 1 sur 2");
  });
  it("says that the models are narrowed, by an object in use or by the conversation", () => {
    expect(objectsLabel({ kinds: [{ label: "Collections", objects: [choice("b", true, true)] }], held: [] })).toBe("Collections : 1 sur 1, choix du modèle limité");
    expect(objectsLabel({ kinds: [{ label: "Collections", objects: [choice("b", false, true)] }], held: ["b"] })).toBe("Collections : 0 sur 1, choix du modèle limité");
  });
  it("still speaks when the objects are gone", () => {
    expect(objectsLabel({ kinds: [], held: ["b"] })).toBe("Ce que l'agent peut consulter, choix du modèle limité");
  });
});
