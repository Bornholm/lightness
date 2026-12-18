import { describe, expect, it } from "vitest";
import { syncNotice } from "../src/lib/sync";

describe("syncNotice", () => {
  it("says nothing when nothing changed", () => {
    expect(syncNotice({ enabled: true, changes: [] }, "notes-abc123")).toBeNull();
  });

  it("counts the changes", () => {
    const one = syncNotice({ enabled: true, changes: [{ path: "a.md", sha256: "x" }] }, "notes-abc123");
    expect(one).toEqual({ kind: "ok", text: "1 changement est revenu du dossier « notes-abc123 »." });
    const two = syncNotice({ enabled: true, changes: [{ path: "a.md", sha256: "x" }, { path: "b.md", removed: true }] }, "notes-abc123");
    expect(two?.text).toBe("2 changements sont revenus du dossier « notes-abc123 ».");
  });

  it("names the conflict copies and what stayed out, as a warning", () => {
    const notice = syncNotice(
      {
        enabled: true,
        changes: [{ path: "a (Nuage).md", sha256: "x", conflict_of: "a.md" }],
        skipped: [
          { path: "gros.bin", reason: "too_large" },
          { path: "vide", reason: "kind" },
          { path: "très long.md", reason: "name" },
          { path: "verrouillé.md", reason: "unreadable" },
        ],
      },
      "notes-abc123",
    );
    expect(notice?.kind).toBe("warn");
    expect(notice?.text).toContain("« a.md » a changé des deux côtés : la version du dossier est dans « a (Nuage).md ».");
    expect(notice?.text).toContain("« gros.bin » est trop gros");
    expect(notice?.text).toContain("« vide » est un fichier dans le dossier mais un dossier ici");
    expect(notice?.text).toContain("Le nom « très long.md » ne convient pas à un workspace");
    expect(notice?.text).toContain("« verrouillé.md » n'a pas pu être lu dans le dossier");
  });

  it("names the removals that failed here", () => {
    const notice = syncNotice({ enabled: true, changes: [{ path: "a.md", removed: true }, { path: "b.md", removed: true }] }, "notes-abc123", ["b.md"]);
    expect(notice?.kind).toBe("warn");
    expect(notice?.text).toBe("1 changement est revenu du dossier « notes-abc123 ». « b.md » a changé dans le dossier mais n'a pas pu être appliqué ici : il reviendra à la prochaine synchronisation.");
  });
});
