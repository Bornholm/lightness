import { describe, expect, it } from "vitest";
import type { List, Paragraph, Root, Table } from "mdast";
import { fragmentOf, imageType, parseMarkdown, safeHref, slug, workspacePath } from "../src/lib/markdown";
import { readSSE } from "../src/lib/sse";
import { binaryHint, clip, MAX_TOOL_OUTPUT } from "../src/lib/tools";
import { checkPath } from "../src/lib/files";

function stream(chunks: string[]): ReadableStream<Uint8Array> {
  const encoder = new TextEncoder();
  return new ReadableStream({
    start(controller) {
      for (const chunk of chunks) controller.enqueue(encoder.encode(chunk));
      controller.close();
    },
  });
}

describe("readSSE", () => {
  it("reads events split across chunks", async () => {
    const events: [string, string][] = [];
    await readSSE(stream(["event: delta\nda", 'ta: {"content":"é"}\n\n', "event: done\r", '\ndata: {"turn":1}\r\n\r\n']), (e) =>
      events.push([e.event, e.data]),
    );
    expect(events).toEqual([
      ["delta", '{"content":"é"}'],
      ["done", '{"turn":1}'],
    ]);
  });
});

describe("markdown", () => {
  const types = (tree: Root) => tree.children.map((n) => n.type);

  it("keeps HTML as text", () => {
    // A single line break stays in the text: .md-breaks shows it.
    expect(JSON.stringify(parseMarkdown("a\nb"))).toContain('"value":"a\\nb"');
    const tree = parseMarkdown("<img src=x onerror=alert(1)> **gras**");
    const paragraph = tree.children[0] as Paragraph;
    expect(paragraph.type).toBe("paragraph");
    expect(paragraph.children[0]).toMatchObject({ type: "html", value: "<img src=x onerror=alert(1)>" });
    expect(paragraph.children.at(-1)).toMatchObject({ type: "strong" });
  });

  it("drops links that would run something", () => {
    expect(safeHref("javascript:alert(1)")).toBeNull();
    expect(safeHref("data:text/html,x")).toBeNull();
    expect(safeHref("//evil.example")).toBeNull();
    expect(safeHref("https://exemple.fr")).toBe("https://exemple.fr");
    expect(safeHref("/\\evil.example")).toBeNull();
    expect(safeHref("/\t/evil.example")).toBeNull();
    expect(safeHref("/a\nb")).toBeNull();
    expect(safeHref("\\\\evil.example")).toBeNull();
    expect(safeHref("#a\\b")).toBe("#a\\b");
    expect(workspacePath("a\\..\\b.md", "")).toBeNull();
    expect(workspacePath("%20doc.md", "a")).toBe("a/ doc.md");
    expect(workspacePath("100%.md", "a")).toBe("a/100%.md");
    expect(workspacePath("a/%2E%2E/%2E%2E/x.md", "")).toBeNull();
    expect(fragmentOf("guide.md#mise%20en%20route")).toBe("mise en route");
  });

  it("reads code blocks, lists and headings", () => {
    const tree = parseMarkdown("# Titre\n\n- a\n- `b`\n\n```sh\nls -l\n```");
    expect(types(tree)).toEqual(["heading", "list", "code"]);
    expect(tree.children[2]).toMatchObject({ type: "code", lang: "sh", value: "ls -l" });
  });

  it("reads the tables, task lists and strikethrough of GitHub", () => {
    const tree = parseMarkdown("| Page | Contenu |\n|---|:-:|\n| 1 | Couverture |\n\n- [x] fait\n- [ ] à faire\n\n~~barré~~");
    expect(types(tree)).toEqual(["table", "list", "paragraph"]);
    const table = tree.children[0] as Table;
    expect(table.align).toEqual([null, "center"]);
    expect(table.children).toHaveLength(2);
    expect((tree.children[1] as List).children.map((item) => item.checked)).toEqual([true, false]);
    expect((tree.children[2] as Paragraph).children[0].type).toBe("delete");
  });

  it("keeps the front matter of a file apart", () => {
    const tree = parseMarkdown("---\nname: Charte\n---\n\n# Titre", { frontmatter: true });
    expect(types(tree)).toEqual(["yaml", "heading"]);
    // A message has no front matter: its rules stay rules.
    expect(types(parseMarkdown("---\nentre\n---\n\nfin"))[0]).toBe("thematicBreak");
  });

  it("resolves the files of the workspace a link or an image names", () => {
    expect(workspacePath("logo.png", "design-systems/cadoles")).toBe("design-systems/cadoles/logo.png");
    expect(workspacePath("../memory/a.md", "design-systems")).toBe("memory/a.md");
    expect(workspacePath("./a%20b.md", "")).toBe("a b.md");
    expect(workspacePath("../../etc/passwd", "docs")).toBeNull();
    // An absolute path starts from the root of the workspace, never above.
    expect(workspacePath("/memory/a.md", "design-systems")).toBe("memory/a.md");
    expect(workspacePath("/../x", "")).toBeNull();
    expect(workspacePath("//evil.example/x.png", "")).toBeNull();
    expect(workspacePath("#titre", "")).toBeNull();
    expect(workspacePath("https://exemple.fr/x.png", "")).toBeNull();
    expect(workspacePath("javascript:alert(1)", "")).toBeNull();
    expect(imageType("a/B.PNG")).toBe("image/png");
    expect(imageType("a/b.html")).toBeNull();
    expect(slug("Les  Échéances, 2027 !")).toBe("les--échéances-2027-");
  });
});

describe("clip", () => {
  it("bounds what goes back to the model and says it was cut", () => {
    const long = "é".repeat(MAX_TOOL_OUTPUT);
    const out = clip(long);
    expect(new TextEncoder().encode(out).length).toBeLessThan(MAX_TOOL_OUTPUT + 100);
    expect(out).toMatch(/\[output cut: \d+ more bytes were not shown\]$/);
    expect(out).not.toContain("�");
    expect(clip("court")).toBe("court");
  });
});

describe("checkPath", () => {
  it("accepts relative paths inside the workspace only", () => {
    expect(checkPath("notes.md")).toBe("notes.md");
    expect(checkPath("./a/b.txt/")).toBe("a/b.txt");
    expect(checkPath("../x")).toBeNull();
    expect(checkPath("/etc/passwd")).toBeNull();
    expect(checkPath("a//b")).toBeNull();
  });
});

describe("binaryHint", () => {
  it("sends a PDF to pdf_read and says the others cannot be read", () => {
    expect(binaryHint("read_file", "read_file /home/user/Charte graphique V03.pdf: not a UTF-8 text file")).toMatch(/read a PDF with pdf_read/);
    expect(binaryHint("read_file", "read_file /home/user/logo.png: not a UTF-8 text file")).toMatch(/ask the user for a text version/);
    expect(binaryHint("read_file", "read_file /home/user/a.txt: no such file")).toBe("");
    expect(binaryHint("shell_exec", "not a UTF-8 text file")).toBe("");
  });
});

describe("commands of the conversation", () => {
  it("reads a command, not a path nor an escaped slash", async () => {
    const { parseCommand, unescapeSlash } = await import("../src/lib/commands");
    expect(parseCommand("/reset")).toEqual({ name: "reset", args: "" });
    expect(parseCommand("  /review  src/a.ts  ")).toEqual({ name: "review", args: "src/a.ts" });
    expect(parseCommand("/home/user/a.md est-il lu ?")).toBeNull();
    expect(parseCommand("//reset")).toBeNull();
    expect(parseCommand("bonjour /reset")).toBeNull();
    expect(unescapeSlash("//reset tel quel")).toBe("/reset tel quel");
    expect(unescapeSlash("bonjour")).toBe("bonjour");
  });

  it("suggests by the start of the name, and the built-in ones win", async () => {
    const { BUILTIN, mergeCommands, suggest } = await import("../src/lib/commands");
    const mine = { name: "reset", description: "la mienne", source: "workspace" as const };
    const review = { name: "review", description: "relis", source: "workspace" as const };
    const all = mergeCommands(BUILTIN, [mine, review, { name: "Bad Name", description: "", source: "plugin" as const }]);
    expect(all.map((c) => c.name)).toEqual(["help", "compact", "reset", "review"]);
    expect(all.find((c) => c.name === "reset")!.source).toBe("builtin");
    expect(suggest(all, "/re").map((c) => c.name)).toEqual(["reset", "review"]);
    expect(suggest(all, "/reset ")).toEqual([]);
    expect(suggest(all, "bonjour")).toEqual([]);
  });
});

describe("callHint", async () => {
  const { callHint } = await import("../src/components/Chat");
  const call = (name: string, args: unknown) => ({ id: "c", name, arguments: typeof args === "string" ? args : JSON.stringify(args), side: "local" as const });

  it("names what a call does on one line", () => {
    expect(callHint(call("shell_exec", { script: "\n  ls -la\necho fin" }))).toBe("ls -la");
    expect(callHint(call("write_file", { content: "texte", path: "notes.md" }))).toBe("notes.md");
    expect(callHint(call("load_skill", { id: "admin:amatl@1" }))).toBe("admin:amatl@1");
  });

  it("says nothing when no argument fits", () => {
    expect(callHint(call("list_dir", {}))).toBe("");
    expect(callHint(call("shell_exec", "{not json"))).toBe("");
    expect(callHint(call("render_pdf", { html: "<p>", page: 2 }))).toBe("");
  });
});

describe("itemsOf", async () => {
  const { itemsOf } = await import("../src/components/Chat");
  let seq = 0;
  const call = (id: string) => ({ id, name: "shell_exec", arguments: "{}", side: "local" as const });
  const msg = (role: string, content: string, calls: string[] = []): any => ({ id: `m${++seq}`, seq, turn_id: "t", role, content, tool_calls: calls.map(call) });
  const kinds = (items: ReturnType<typeof itemsOf>) => items.map((i) => (i.kind === "calls" ? `calls:${i.entries.map((e) => e.call.id).join(",")}` : i.kind));

  it("puts the calls made in a row, with no words between them, in one group", () => {
    const messages = [msg("user", "fais"), msg("assistant", "Je regarde.", ["a", "b"]), msg("tool", "ok"), msg("assistant", "", ["c"]), msg("tool", "ok"), msg("assistant", "Voilà.", ["d"])];
    expect(kinds(itemsOf(messages, [], () => null))).toEqual(["user", "text", "calls:a,b,c", "text", "calls:d"]);
  });

  it("lets a call that brings something, a message of the user or a mark break the group", () => {
    const messages = [msg("assistant", "", ["a", "b", "c"]), msg("user", "encore"), msg("assistant", "", ["d"])];
    const marks = [{ kind: "reset", after_seq: messages[2].seq, at: "" }] as any;
    expect(kinds(itemsOf(messages, marks, ({ call }) => (call.id === "b" ? "call" : null)))).toEqual(["calls:a", "call", "calls:c", "user", "calls:d", "mark"]);
  });
});
