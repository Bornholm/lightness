import { describe, expect, it } from "vitest";
import { parseInline, parseMarkdown, safeHref } from "../src/lib/markdown";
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
  it("keeps HTML as text", () => {
    const blocks = parseMarkdown("<img src=x onerror=alert(1)> **gras**");
    expect(blocks).toEqual([
      {
        type: "p",
        children: [
          { type: "text", text: "<img src=x onerror=alert(1)> " },
          { type: "strong", children: [{ type: "text", text: "gras" }] },
        ],
      },
    ]);
  });

  it("drops links that would run something", () => {
    expect(safeHref("javascript:alert(1)")).toBeNull();
    expect(safeHref("data:text/html,x")).toBeNull();
    expect(safeHref("//evil.example")).toBeNull();
    expect(safeHref("https://exemple.fr")).toBe("https://exemple.fr");
    expect(parseInline("[x](javascript:alert(1))")).toEqual([{ type: "text", text: "[x](javascript:alert(1)" }, { type: "text", text: ")" }]);
  });

  it("reads code blocks, lists and headings", () => {
    const blocks = parseMarkdown("# Titre\n\n- a\n- `b`\n\n```sh\nls -l\n```");
    expect(blocks.map((b) => b.type)).toEqual(["h", "list", "code"]);
    expect(blocks[2]).toEqual({ type: "code", lang: "sh", text: "ls -l" });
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
