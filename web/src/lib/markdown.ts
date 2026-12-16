// Markdown of the messages and of the files: CommonMark and GitHub's
// extensions (tables, task lists, strikethrough, footnotes, autolinks). The
// parser builds a tree that the page renders as elements: no HTML of the
// model, a file or a tool ever reaches the DOM as markup. HTML in the source
// shows as text.

import type { Definition, Nodes, Root } from "mdast";
import { fromMarkdown } from "mdast-util-from-markdown";
import { frontmatterFromMarkdown } from "mdast-util-frontmatter";
import { gfmFromMarkdown } from "mdast-util-gfm";
import { frontmatter } from "micromark-extension-frontmatter";
import { gfm } from "micromark-extension-gfm";

export type { Nodes, Root };

/**
 * Reads Markdown. With frontmatter, the header of a file (--- yaml ---)
 * shows as such, not as a rule and a heading: a message has none.
 */
export function parseMarkdown(source: string, options: { frontmatter?: boolean } = {}): Root {
  if (!options.frontmatter) return fromMarkdown(source, { extensions: [gfm()], mdastExtensions: [gfmFromMarkdown()] });
  return fromMarkdown(source, {
    extensions: [gfm(), frontmatter(["yaml"])],
    mdastExtensions: [gfmFromMarkdown(), frontmatterFromMarkdown(["yaml"])],
  });
}

/** The definitions of the references, [label]: url, by their identifier. */
export function definitions(tree: Root): Map<string, Definition> {
  const out = new Map<string, Definition>();
  const visit = (node: Nodes) => {
    if (node.type === "definition" && !out.has(node.identifier)) out.set(node.identifier, node);
    if ("children" in node) for (const child of node.children) visit(child as Nodes);
  };
  visit(tree);
  return out;
}

/** Only links that leave nothing to run: web pages, mail, local anchors. */
export function safeHref(href: string): string | null {
  const trimmed = href.trim();
  // A browser drops tabs and line breaks from a URL: /<tab>/host is //host.
  if (/[\u0000-\u001f\u007f]/.test(trimmed)) return null;
  if (/^(https?:|mailto:)/i.test(trimmed)) return trimmed;
  // A browser reads a backslash as a slash: /\host is another site.
  if (/^[#/]/.test(trimmed) && !/^[/\\]{2}/.test(trimmed) && !trimmed.split("#")[0].includes("\\")) return trimmed;
  return null;
}

/**
 * The file of the workspace a link or image names: relative, from the
 * folder base ("" for the root), or absolute, from the root of the
 * workspace. Null when it names none: a scheme, a host, an anchor, or a way
 * out of the workspace.
 */
export function workspacePath(url: string, base: string): string | null {
  let trimmed = url.trim();
  if (!trimmed || /^[a-z][a-z0-9+.-]*:/i.test(trimmed) || trimmed.startsWith("//") || trimmed.startsWith("#")) return null;
  if (trimmed.startsWith("/")) {
    trimmed = trimmed.slice(1);
    base = "";
  }
  const raw = trimmed.replace(/[?#].*$/, "");
  if (raw.includes("\\")) return null;
  // Each name decoded apart: one that is no escape, as 100%.md, is kept as
  // written. A decoded slash still separates names.
  const names = raw.split("/").flatMap((name) => {
    try {
      return decodeURIComponent(name).split("/");
    } catch {
      return [name];
    }
  });
  const segments = base ? base.split("/") : [];
  for (const segment of names) {
    if (segment === "" || segment === ".") continue;
    if (segment === "..") {
      if (segments.length === 0) return null;
      segments.pop();
      continue;
    }
    segments.push(segment);
  }
  // As checkPath, but a name may start or end with a space: it is the
  // name of a file, not a path someone typed.
  if (segments.length === 0 || segments.some((segment) => /[\u0000-\u001f\u007f\\]/.test(segment))) return null;
  return segments.join("/");
}

const IMAGE_TYPES: Record<string, string> = {
  png: "image/png",
  jpg: "image/jpeg",
  jpeg: "image/jpeg",
  gif: "image/gif",
  webp: "image/webp",
  avif: "image/avif",
  svg: "image/svg+xml",
  bmp: "image/bmp",
  ico: "image/x-icon",
};

/** The type of an image file of the workspace, by its suffix, or null. */
export function imageType(path: string): string | null {
  const suffix = /\.([a-z0-9]+)$/i.exec(path)?.[1]?.toLowerCase() ?? "";
  return IMAGE_TYPES[suffix] ?? null;
}

/** The anchor a link names after its #, decoded, or "". */
export function fragmentOf(url: string): string {
  const hash = url.indexOf("#");
  if (hash < 0) return "";
  try {
    return decodeURIComponent(url.slice(hash + 1));
  } catch {
    return url.slice(hash + 1);
  }
}

/** The folder of a file, "" at the root. */
export function folderOf(path: string): string {
  const slash = path.lastIndexOf("/");
  return slash < 0 ? "" : path.slice(0, slash);
}

/**
 * The anchor of a heading, as GitHub makes it: lower case, punctuation
 * dropped, spaces as hyphens. A link #anchor reaches it.
 */
export function slug(text: string): string {
  return text
    .trim()
    .toLowerCase()
    .replace(/[^\p{L}\p{N}\s_-]/gu, "")
    .replace(/\s/g, "-");
}
