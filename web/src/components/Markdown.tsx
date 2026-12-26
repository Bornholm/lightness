import { createContext, Fragment, type ComponentChildren } from "preact";
import { useContext, useEffect, useId, useLayoutEffect, useMemo, useRef, useState } from "preact/hooks";
import type { Definition, FootnoteDefinition, Nodes, Root, TableRow } from "mdast";
import { definitions, folderOf, fragmentOf, imageType, parseMarkdown, safeHref, slug, workspacePath } from "../lib/markdown";

/** What Markdown may reach of the workspace: its files, read and opened. */
export interface MarkdownFiles {
  /** The version of a file: an image is read again when it changes. */
  version: (path: string) => string;
  /** The URL of a version of an image, read once and shared. */
  image: (path: string, version: string) => Promise<string>;
  /** The same, when that version was read already. */
  cachedImage: (path: string, version: string) => string | undefined;
  /** An image shows a URL, then no longer does: kept valid meanwhile. */
  holdImage: (url: string) => void;
  releaseImage: (url: string) => void;
  /** Opens a file, at the heading a fragment names if any. */
  open: (path: string, fragment?: string) => void;
  /** The files and folders of the workspace, by path. */
  kinds: () => Map<string, "file" | "dir">;
}

/** The id of a heading, below the prefix of a rendering: apart from the notes. */
export function headingID(anchor: string): string {
  return `h-${anchor}`;
}

export const MarkdownFilesContext = createContext<MarkdownFiles | null>(null);

/**
 * What a rendering gathers on its way: the notes referenced and the anchors
 * of the headings. A new Scope for each rendering of a whole document.
 */
interface Scope {
  /** The folder relative links and images start from. */
  base: string;
  /** Added to the level of the headings, to sit below those of the page. */
  shift: number;
  definitions: Map<string, Definition>;
  footnotes: string[];
  /** How many times each note was referenced so far. */
  references: Map<string, number>;
  /** The anchors of the headings so far, made unique as GitHub does. */
  anchors: Map<string, number>;
  /** How many times each image of the workspace was met: its key. */
  images: Map<string, number>;
  /** Every anchor given to a heading, suffixed ones included. */
  taken: Set<string>;
  /** Makes the anchors of the footnotes unique in the page. */
  prefix: string;
  files: MarkdownFiles | null;
  /** Inside a link: no link may be nested in it. */
  inLink?: boolean;
  /** The kinds of the workspace paths, listed once per rendering. */
  kinds?: Map<string, "file" | "dir">;
}

/**
 * An image of the workspace, read as a blob. Nothing leaves the page. The
 * URL comes from a cache the page shares: mounted again, or cited twice,
 * the image is not read again, unless its file changed.
 */
function WorkspaceImage({ path, version, alt, title, files }: { path: string; version: string; alt: string; title?: string | null; files: MarkdownFiles }) {
  const [url, setUrl] = useState<string | null>(null);
  // The URL this image holds: taken the moment it is handed over, so a
  // newer version read by another view cannot release it before it shows.
  const held = useRef<string | null>(null);
  // A URL from the cache's read comes held already; one taken from the
  // cache directly is held here.
  const show = (next: string, alreadyHeld: boolean) => {
    if (next === held.current) {
      if (alreadyHeld) files.releaseImage(next);
      return;
    }
    if (!alreadyHeld) files.holdImage(next);
    if (held.current) files.releaseImage(held.current);
    held.current = next;
    setUrl(next);
  };

  // Before the first paint when the cache has it: no flash of the text.
  useLayoutEffect(() => {
    let alive = true;
    const cached = files.cachedImage(path, version);
    if (cached) {
      show(cached, false);
      return;
    }
    files
      .image(path, version)
      .then((next) => (alive ? show(next, true) : files.releaseImage(next)))
      .catch(() => {
        if (!alive) return;
        // Another view may have read it meanwhile.
        const again = files.cachedImage(path, version);
        if (again) show(again, false);
      });
    return () => {
      alive = false;
    };
  }, [path, version, files]);

  useEffect(
    () => () => {
      if (held.current) files.releaseImage(held.current);
      held.current = null;
    },
    [files],
  );

  // Not read yet, or not readable. A newer version that could not be read
  // leaves the one shown.
  if (!url) return <span class="md-missing">{alt || path}</span>;
  return <img class="md-img" src={url} alt={alt} title={title ?? undefined} />;
}

function image(url: string, alt: string, title: string | null | undefined, scope: Scope, key: number) {
  const path = workspacePath(url, scope.base);
  if (path && imageType(path) && scope.files) {
    // Keyed by its path, not by its place: an edit above it does not read
    // it again.
    const n = (scope.images.get(path) ?? 0) + 1;
    scope.images.set(path, n);
    return <WorkspaceImage key={`img:${path}:${n}`} path={path} version={scope.files.version(path)} alt={alt} title={title} files={scope.files} />;
  }
  // An image from elsewhere is not loaded: it would tell a server the page
  // was read. Its link stays.
  const href = safeHref(url);
  const label = alt || url;
  return href && !scope.inLink ? (
    <a key={key} class="md-missing" href={href} target="_blank" rel="noopener noreferrer">
      {label}
    </a>
  ) : (
    <span key={key} class="md-missing">
      {label}
    </span>
  );
}

function link(url: string, title: string | null | undefined, children: ComponentChildren, scope: Scope, key: number) {
  const trimmed = url.trim();
  // A heading of the same document: its anchor carries the prefix.
  if (trimmed.startsWith("#") && trimmed.length > 1) {
    return (
      <a key={key} href={`#${scope.prefix}${headingID(slug(fragmentOf(trimmed)))}`} title={title ?? undefined}>
        {children}
      </a>
    );
  }
  // A file of the workspace opens in the explorer.
  const path = workspacePath(trimmed, scope.base);
  if (path && scope.files) {
    const files = scope.files;
    // Only a file opens: a folder or a missing path stays text.
    scope.kinds ??= files.kinds();
    const kind = scope.kinds.get(path) ?? null;
    // A root path that is no file of the workspace may be a page of the
    // site: it stays a link.
    if (kind !== "file" && !(kind === null && trimmed.startsWith("/") && safeHref(trimmed))) {
      return (
        <span key={key} class="md-missing" title={kind === "dir" ? `Dossier ${path}` : `${path} n'existe pas`}>
          {children}
        </span>
      );
    }
    if (kind === "file") {
      const fragment = fragmentOf(trimmed);
      return (
        <button key={key} type="button" class="md-link" title={`Ouvrir ${path}`} onClick={() => files.open(path, fragment || undefined)}>
          {children}
        </button>
      );
    }
  }
  // A bare # goes nowhere: no new tab for it.
  if (trimmed === "#") return <span key={key}>{children}</span>;
  const href = safeHref(trimmed);
  if (href) {
    return (
      <a key={key} href={href} title={title ?? undefined} target="_blank" rel="noopener noreferrer">
        {children}
      </a>
    );
  }
  return <span key={key}>{children}</span>;
}

/** The content of a link: an image from elsewhere in it is no link of its own. */
function inLink(children: Nodes[], scope: Scope): ComponentChildren {
  const outer = scope.inLink;
  scope.inLink = true;
  try {
    return nodes(children, scope);
  } finally {
    scope.inLink = outer;
  }
}

/** The text of a node, without its marks. */
function text(node: Nodes): string {
  if ("value" in node && typeof node.value === "string") return node.value;
  if ("children" in node) return (node.children as Nodes[]).map(text).join("");
  return "";
}

function nodes(list: Nodes[], scope: Scope): ComponentChildren {
  return list.map((node, i) => render(node, scope, i));
}

function row(tableRow: TableRow, cell: "th" | "td", align: (string | null | undefined)[], scope: Scope, key: number, labels: string[] = []) {
  return (
    <tr key={key}>
      {tableRow.children.map((c, i) => {
        const Cell = cell;
        const a = align[i];
        return (
          <Cell key={i} style={a ? { textAlign: a } : undefined} data-label={(i > 0 && labels[i]) || undefined}>
            {nodes(c.children, scope)}
          </Cell>
        );
      })}
    </tr>
  );
}

function render(node: Nodes, scope: Scope, key: number): ComponentChildren {
  switch (node.type) {
    case "root":
      return nodes(node.children, scope);
    case "text":
      return node.value;
    case "html":
      // HTML is text here: it never becomes markup.
      return node.value;
    case "paragraph":
      return <p key={key}>{nodes(node.children, scope)}</p>;
    case "heading": {
      const Tag = `h${Math.min(6, node.depth + scope.shift)}` as "h3";
      // foo, foo-1, foo-2, skipping a suffix another heading took already.
      const base = slug(text(node));
      let seen = scope.anchors.get(base) ?? 0;
      let anchor = seen === 0 ? base : `${base}-${seen}`;
      while (scope.taken.has(anchor)) anchor = `${base}-${++seen}`;
      scope.anchors.set(base, seen + 1);
      scope.taken.add(anchor);
      return (
        <Tag key={key} class="md-h" id={`${scope.prefix}${headingID(anchor)}`}>
          {nodes(node.children, scope)}
        </Tag>
      );
    }
    case "thematicBreak":
      return <hr key={key} />;
    case "blockquote":
      return <blockquote key={key}>{nodes(node.children, scope)}</blockquote>;
    case "list": {
      const items = node.children.map((item, i) => (
        <li key={i} class={item.checked === null || item.checked === undefined ? undefined : "md-task"}>
          {item.checked === null || item.checked === undefined ? null : <input type="checkbox" checked={item.checked} disabled aria-label={item.checked ? "Fait" : "À faire"} />}
          {/* A tight list keeps its items on one line, without paragraphs. */}
          {item.spread ? nodes(item.children, scope) : item.children.map((child, j) => (child.type === "paragraph" ? <Fragment key={j}>{nodes(child.children, scope)}</Fragment> : render(child, scope, j)))}
        </li>
      ));
      return node.ordered ? (
        <ol key={key} start={node.start ?? undefined}>
          {items}
        </ol>
      ) : (
        <ul key={key}>{items}</ul>
      );
    }
    case "listItem":
      return <li key={key}>{nodes(node.children, scope)}</li>;
    case "code":
      return (
        <pre key={key} class="md-code" data-lang={node.lang || undefined}>
          <code>{node.value}</code>
        </pre>
      );
    case "yaml":
      return (
        <pre key={key} class="md-code md-frontmatter" aria-label="En-tête du document">
          <code>{node.value}</code>
        </pre>
      );
    case "inlineCode":
      return <code key={key}>{node.value}</code>;
    case "emphasis":
      return <em key={key}>{nodes(node.children, scope)}</em>;
    case "strong":
      return <strong key={key}>{nodes(node.children, scope)}</strong>;
    case "delete":
      return <del key={key}>{nodes(node.children, scope)}</del>;
    case "break":
      return <br key={key} />;
    case "link":
      return link(node.url, node.title, inLink(node.children, scope), scope, key);
    case "image":
      return image(node.url, node.alt ?? "", node.title, scope, key);
    case "linkReference": {
      const definition = scope.definitions.get(node.identifier);
      if (!definition) return <span key={key}>{nodes(node.children, scope)}</span>;
      return link(definition.url, definition.title, inLink(node.children, scope), scope, key);
    }
    case "imageReference": {
      const definition = scope.definitions.get(node.identifier);
      if (!definition) return node.alt ?? "";
      return image(definition.url, node.alt ?? "", definition.title, scope, key);
    }
    case "definition":
      return null;
    case "footnoteReference": {
      if (!scope.footnotes.includes(node.identifier)) scope.footnotes.push(node.identifier);
      const n = scope.footnotes.indexOf(node.identifier) + 1;
      // Each reference has its own anchor; the note leads back to the first.
      const k = (scope.references.get(node.identifier) ?? 0) + 1;
      scope.references.set(node.identifier, k);
      return (
        <sup key={key} class="md-fnref">
          <a href={`#${scope.prefix}fn-${n}`} id={`${scope.prefix}fnref-${n}${k > 1 ? `-${k}` : ""}`} aria-label={`Note ${n}`}>
            {n}
          </a>
        </sup>
      );
    }
    case "footnoteDefinition":
      // Listed at the end, in the order of the references.
      return null;
    case "table": {
      const [head, ...body] = node.children;
      const align = node.align ?? [];
      // In a narrow box each row is an item of a list, and a cell says its
      // column.
      const labels = head ? head.children.map(text) : [];
      return (
        <div key={key} class="table-wrap">
          <table>
            {head && <thead>{row(head, "th", align, scope, 0)}</thead>}
            {body.length > 0 && <tbody>{body.map((r, i) => row(r, "td", align, scope, i, labels))}</tbody>}
          </table>
        </div>
      );
    }
    case "tableRow":
      return row(node, "td", [], scope, key);
    case "tableCell":
      return <td key={key}>{nodes(node.children, scope)}</td>;
    default:
      return null;
  }
}

function Footnotes({ tree, scope }: { tree: Root; scope: Scope }) {
  if (scope.footnotes.length === 0) return null;
  const byID = new Map<string, FootnoteDefinition>();
  // A note may be defined inside a quote or a list.
  const collect = (node: Nodes) => {
    if (node.type === "footnoteDefinition" && !byID.has(node.identifier)) byID.set(node.identifier, node);
    if ("children" in node) for (const child of node.children as Nodes[]) collect(child);
  };
  collect(tree);
  // A note may reference another one first seen here: the list grows while
  // it is read.
  const items = [];
  for (let i = 0; i < scope.footnotes.length; i++) {
    const id = scope.footnotes[i];
    const definition = byID.get(id);
    items.push(
      <li key={id} id={`${scope.prefix}fn-${i + 1}`}>
        {definition ? nodes(definition.children, scope) : null}{" "}
        <a href={`#${scope.prefix}fnref-${i + 1}`} aria-label="Retour au texte">
          ↩
        </a>
      </li>,
    );
  }
  return (
    <section class="md-footnotes" aria-label="Notes">
      <ol>{items}</ol>
    </section>
  );
}

/**
 * Markdown as elements: text is never parsed as HTML. path is the file the
 * source comes from, if any: its relative links and images start from its
 * folder, else from the root of the workspace. breaks keeps the line
 * breaks inside a paragraph, as a message is written.
 */
export function Markdown({ source, path, shift = 2, breaks = true }: { source: string; path?: string; shift?: number; breaks?: boolean }) {
  const files = useContext(MarkdownFilesContext);
  const prefix = `md${useId().replace(/[^A-Za-z0-9_-]/g, "")}-`;
  // A front matter belongs to a file, not to a message.
  const tree = useMemo(() => parseMarkdown(source, { frontmatter: path !== undefined }), [source, path]);
  const scope: Scope = { base: path ? folderOf(path) : "", shift, definitions: definitions(tree), footnotes: [], references: new Map(), anchors: new Map(), images: new Map(), taken: new Set(), prefix, files };
  const body = render(tree, scope, 0);
  return (
    // A message keeps its line breaks; a file reads as Markdown does.
    // data-prefix tells a reader of the page the ids of its headings.
    <div class={breaks ? "md md-breaks" : "md"} data-prefix={prefix}>
      {body}
      <Footnotes tree={tree} scope={scope} />
    </div>
  );
}
