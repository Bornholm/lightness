import { describe, expect, it } from "vitest";
import { ancestors, isHidden, loadTreeState, saveTreeState, visibleRows } from "../src/lib/filetree";

const rows = [".design", ".design/BRIEF.md", "README.md", "data", "data/a.csv", "data/sub", "data/sub/b.csv", "data/.cache", "notes.md"].map((path) => ({
  path,
  dir: !path.includes(".") || path === ".design" || path === "data/.cache",
}));
const paths = (list: { path: string }[]) => list.map((r) => r.path);

describe("the file explorer", () => {
  it("knows hidden paths and the folders of a path", () => {
    expect(isHidden(".design/BRIEF.md")).toBe(true);
    expect(isHidden("data/.cache")).toBe(true);
    expect(isHidden("data/a.csv")).toBe(false);
    expect(ancestors("data/sub/b.csv")).toEqual(["data", "data/sub"]);
    expect(ancestors("notes.md")).toEqual([]);
  });

  it("shows the top of the tree, folded and without hidden files, by default", () => {
    expect(paths(visibleRows(rows, new Set(), false))).toEqual(["README.md", "data", "notes.md"]);
  });

  it("shows what a folder holds once unfolded, and the hidden files on demand", () => {
    expect(paths(visibleRows(rows, new Set(["data"]), false))).toEqual(["README.md", "data", "data/a.csv", "data/sub", "notes.md"]);
    expect(paths(visibleRows(rows, new Set(["data"]), true))).toEqual([".design", "README.md", "data", "data/a.csv", "data/sub", "data/.cache", "notes.md"]);
    // A folder inside a folded one stays out, even unfolded.
    expect(paths(visibleRows(rows, new Set(["data/sub"]), false))).toEqual(["README.md", "data", "notes.md"]);
  });

  it("always shows the open file, hidden or folded away", () => {
    expect(paths(visibleRows(rows, new Set(), false, ".design/BRIEF.md"))).toEqual([".design", ".design/BRIEF.md", "README.md", "data", "notes.md"]);
    expect(paths(visibleRows(rows, new Set(), false, "data/sub/b.csv"))).toEqual(["README.md", "data", "data/a.csv", "data/sub", "data/sub/b.csv", "notes.md"]);
  });

  it("remembers its state per workspace, and starts over on a value it cannot read", () => {
    const store = new Map<string, string>();
    const storage = { getItem: (k: string) => store.get(k) ?? null, setItem: (k: string, v: string) => void store.set(k, v) };
    saveTreeState("ws1", { expanded: ["data"], showHidden: true }, storage);
    expect(loadTreeState("ws1", storage)).toEqual({ expanded: ["data"], showHidden: true });
    expect(loadTreeState("ws2", storage)).toEqual({ expanded: [], showHidden: false });
    store.set("lightness:files:ws3", "{pas du json");
    expect(loadTreeState("ws3", storage)).toEqual({ expanded: [], showHidden: false });
  });
});
