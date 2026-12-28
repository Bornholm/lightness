import { useEffect, useLayoutEffect, useRef, useState } from "preact/hooks";
import { ancestors, isHidden, loadTreeState, saveTreeState, type TreeState, visibleRows } from "../lib/filetree";
import type { FileRow } from "../app/controller";
import { useController } from "../app/hooks";
import { viewerFor } from "../lib/extensions";
import { headingID, Markdown } from "./Markdown";
import { slug } from "../lib/markdown";
import { checkPath } from "../lib/files";
import { ExtensionFrame } from "./Extensions";
import { Icon } from "./Icon";
import { Menu, type MenuEntry } from "./Menu";
import { ShareDialog } from "./Share";

export function formatSize(n: number): string {
  if (n >= 1 << 20) return `${(n / (1 << 20)).toFixed(1).replace(".", ",")} Mio`;
  if (n >= 1 << 10) return `${(n / (1 << 10)).toFixed(1).replace(".", ",")} Kio`;
  return `${n} o`;
}

type FormMode = { kind: "file" | "dir" } | { kind: "rename"; from: string };

function PathForm({ mode, onDone }: { mode: FormMode; onDone: () => void }) {
  const c = useController();
  const [value, setValue] = useState(mode.kind === "rename" ? mode.from : "");
  const [error, setError] = useState("");
  const input = useRef<HTMLInputElement>(null);
  useEffect(() => input.current?.focus(), []);

  const label =
    mode.kind === "rename" ? `Nouveau chemin de ${mode.from}` : mode.kind === "file" ? "Nom du nouveau fichier" : "Nom du nouveau dossier";

  const submit = async (event: Event) => {
    event.preventDefault();
    const path = checkPath(value);
    if (!path) {
      setError("Chemin invalide : un chemin relatif, sans « .. ».");
      return;
    }
    if (c.files().some((f) => f.path === path)) {
      setError("Ce chemin existe déjà.");
      return;
    }
    try {
      if (mode.kind === "rename") await c.rename(mode.from, path);
      else if (mode.kind === "file") await c.writeText(path, "");
      else await c.makeDir(path);
      onDone();
    } catch (err) {
      setError((err as Error).message);
    }
  };

  return (
    <form class="path-form" onSubmit={submit}>
      <label>
        {label}
        <input
          ref={input}
          type="text"
          value={value}
          spellcheck={false}
          autocomplete="off"
          aria-invalid={error ? "true" : undefined}
          aria-describedby={error ? "path-form-error" : undefined}
          onInput={(e) => setValue((e.target as HTMLInputElement).value)}
          onKeyDown={(e) => e.key === "Escape" && onDone()}
        />
      </label>
      {error && (
        <p id="path-form-error" class="field-error" role="alert">
          {error}
        </p>
      )}
      <div class="row">
        <button class="btn primary" type="submit">
          Valider
        </button>
        <button class="btn quiet" type="button" onClick={onDone}>
          Annuler
        </button>
      </div>
    </form>
  );
}

const MARKDOWN = /\.(md|markdown)$/i;

/** The characters of Markdown a phone keyboard hides two levels down. */
const INSERT_KEYS = ["#", "|", "-", "*", "`", "["];

/** A heading of a file a link asked for; n tells one request from the next. */
export interface Anchor {
  path: string;
  fragment: string;
  n: number;
}

function Editor({
  path,
  hidden,
  narrow,
  anchor,
  onDirty,
  onBack,
}: {
  path: string;
  hidden: boolean;
  narrow: boolean;
  anchor?: Anchor | null;
  onDirty: (path: string, dirty: boolean) => void;
  onBack: () => void;
}) {
  const c = useController();
  const [content, setContent] = useState<string | null>(null);
  const [binary, setBinary] = useState(false);
  const [dirty, setDirty] = useState(false);
  const [message, setMessage] = useState("");
  const area = useRef<HTMLTextAreaElement>(null);
  const previewRef = useRef<HTMLDivElement>(null);
  const id = `editor-${path.replace(/[^A-Za-z0-9_-]/g, "_")}`;
  // An extension may show this kind of file. A text file opens on its
  // preview, and the user can switch to the source.
  const viewer = viewerFor(c.extensions, path);
  const [preview, setPreview] = useState(true);
  // The viewer did not answer in time: the editor works as without it.
  const [viewerFailed, setViewerFailed] = useState(false);
  const loaded = binary || content !== null;
  const withViewer = !!viewer && !viewerFailed && loaded;
  const showsViewer = withViewer && (binary || preview);
  // Markdown no extension shows is rendered here.
  const markdown = !viewer && MARKDOWN.test(path) && content !== null;
  const showsMarkdown = markdown && preview;
  const shown = showsViewer || showsMarkdown;
  const previewSource = useRef("");
  if (showsMarkdown && content !== null) previewSource.current = content;
  const version = c.fileVersion(path);

  useEffect(() => {
    let alive = true;
    c.readBytes(path)
      .then((bytes) => {
        if (!alive) return;
        try {
          setContent(new TextDecoder("utf-8", { fatal: true }).decode(bytes));
        } catch {
          setBinary(true);
        }
      })
      .catch((err) => alive && setMessage((err as Error).message));
    return () => {
      alive = false;
    };
  }, [path]);

  // Focus moves to the text with the commit that shows it. A deferred
  // effect could take the focus from wherever the user went meanwhile.
  useLayoutEffect(() => {
    if (content === null) return;
    if (!shown) area.current?.focus();
    // A Markdown file opens on its preview, which takes the focus.
    else if (showsMarkdown) previewRef.current?.focus();
  }, [content === null, shown]);

  // A link opened this file: a Markdown file comes back to its preview.
  useEffect(() => {
    if (anchor && markdown) setPreview(true);
  }, [anchor?.n, markdown]);

  // Then the focus, and the heading the link names, once the file shows:
  // once per request, not at each later switch of the view.
  const applied = useRef(0);
  useLayoutEffect(() => {
    if (!anchor || anchor.n === applied.current || content === null || hidden) return;
    if (markdown && !showsMarkdown) return;
    applied.current = anchor.n;
    if (!showsMarkdown) {
      if (!shown) area.current?.focus();
      return;
    }
    previewRef.current?.focus();
    if (!anchor.fragment) return;
    const root = previewRef.current?.querySelector<HTMLElement>(".md[data-prefix]");
    const id = `${root?.dataset.prefix ?? ""}${headingID(slug(anchor.fragment))}`;
    const target = Array.from(root?.querySelectorAll<HTMLElement>("[id]") ?? []).find((el) => el.id === id);
    target?.scrollIntoView({ block: "start" });
  }, [anchor?.n, showsMarkdown, content === null, hidden]);

  useEffect(() => onDirty(path, dirty), [dirty]);

  const change = (value: string) => {
    setContent(value);
    setDirty(true);
    setMessage("");
  };

  const save = async (event: Event) => {
    event.preventDefault();
    if (content === null) return;
    try {
      await c.writeText(path, content);
      setDirty(false);
      setMessage("Modifications appliquées.");
    } catch (err) {
      setMessage((err as Error).message);
    }
  };

  const insert = (text: string) => {
    const el = area.current;
    if (!el) return;
    el.setRangeText(text, el.selectionStart, el.selectionEnd, "end");
    change(el.value);
    el.focus();
  };

  const parts = path.split("/");
  const size = c.files().find((f) => f.path === path)?.size;

  return (
    <section class="editor" aria-label={`Édition de ${path}`} hidden={hidden}>
      <form
        class="editor-form"
        onSubmit={save}
        onKeyDown={(e) => {
          // From the text or from the preview, as the button: a change to
          // save, and the right to write.
          if ((e.ctrlKey || e.metaKey) && e.key === "s") {
            e.preventDefault();
            if (dirty && c.writer) void save(e);
          }
        }}
      >
        <div class="editor-bar">
          {narrow && (
            <button type="button" class="btn ghost icon" onClick={onBack} aria-label="Revenir aux fichiers" title="Revenir aux fichiers">
              <Icon name="back" size={20} />
            </button>
          )}
          <div class="editor-name">
            {narrow && <span class="editor-title">{parts[parts.length - 1]}</span>}
            <span class="muted">
              {narrow ? parts.slice(0, -1).join("/") || "À la racine" : path}
              {size !== undefined && ` · ${formatSize(size)}`}
            </span>
            <span class="muted editor-state" role="status">
              {message || (dirty ? "Modifications non appliquées." : "")}
            </span>
          </div>
          {(withViewer || markdown) && content !== null && (
            <span class="segments" role="group" aria-label={`Affichage de ${path}`}>
              <button type="button" aria-pressed={preview} aria-label="Aperçu" title="Aperçu" onClick={() => setPreview(true)}>
                <Icon name="eye" />
              </button>
              <button type="button" aria-pressed={!preview} aria-label="Source" title="Source" onClick={() => setPreview(false)}>
                <Icon name="pencil" />
              </button>
            </span>
          )}
          {/* Changes made in the source can be saved from the preview too. */}
          {content !== null && (!shown || dirty) && (
            <button class="btn primary icon" type="submit" disabled={!dirty || !c.writer} aria-label="Enregistrer" title="Enregistrer (Ctrl+S)">
              <Icon name="check" size={18} />
            </button>
          )}
        </div>
        {viewer && withViewer && (
          // Mounted once, then hidden or shown: a frame taken out of the
          // page would load again.
          <ExtensionFrame
            extension={viewer.extension}
            context={{ mode: "viewer", viewer: { id: viewer.viewer.id, title: viewer.viewer.title, path } }}
            title={`${viewer.viewer.title} : ${path}`}
            hidden={!showsViewer}
            fileVersion={[version.data, version.revision]}
            onTimeout={() => setViewerFailed(true)}
          />
        )}
        {markdown && (
          // Mounted once, then hidden or shown, like a viewer: its images are
          // not read again at each switch. It shows the text as it was when
          // last shown, so typing in the source does not render it again.
          <div class="editor-preview" ref={previewRef} tabIndex={-1} hidden={!showsMarkdown}>
            <Markdown source={previewSource.current} path={path} shift={1} breaks={false} />
          </div>
        )}
        {binary && !withViewer && <p class="notice editor-note">Ce fichier n'est pas du texte. Téléchargez-le pour l'ouvrir.</p>}
        {content !== null && (
          <>
            <label class="sr-only" for={id}>
              Contenu de {path}
            </label>
            <textarea
              id={id}
              ref={area}
              value={content}
              spellcheck={false}
              readOnly={!c.writer}
              hidden={shown}
              onInput={(e) => change((e.target as HTMLTextAreaElement).value)}
            />
            {narrow && c.writer && !shown && (
              <div class="key-row" role="group" aria-label="Insérer un caractère">
                {INSERT_KEYS.map((key) => (
                  <button key={key} type="button" class="btn mono" aria-label={`Insérer ${key}`} onClick={() => insert(key)}>
                    {key}
                  </button>
                ))}
              </div>
            )}
          </>
        )}
        {content === null && !binary && !message && <p class="muted editor-note">Lecture…</p>}
        {content === null && message && <p class="notice danger editor-note">{message}</p>}
      </form>
    </section>
  );
}

/**
 * The files open for editing: one tab each. Every editor stays in the page,
 * hidden when its tab is not the active one, so that what was typed in it
 * is still there when the tab comes back.
 */
export function Editors({
  open,
  active,
  anchor,
  narrow,
  onActivate,
  onClose,
  onBack,
}: {
  open: string[];
  active: string | null;
  /** A heading to reach in one of the files, asked for by a link. */
  anchor?: Anchor | null;
  narrow: boolean;
  onActivate: (path: string) => void;
  onClose: (path: string) => void;
  onBack: () => void;
}) {
  const [dirty, setDirty] = useState<Record<string, boolean>>({});
  const mark = (path: string, value: boolean) => setDirty((d) => (!!d[path] === value ? d : { ...d, [path]: value }));
  return (
    <>
      {/* The narrow view shows one file: its bar has the way back. */}
      {!narrow && (
        <div class="file-tabs" role="group" aria-label="Fichiers ouverts">
          {open.map((path) => (
            <div key={path} class="file-tab" data-active={path === active ? "true" : undefined}>
              <button type="button" class="tab-name" aria-current={path === active ? "true" : undefined} title={path} onClick={() => onActivate(path)}>
                <span>{path.split("/").pop()}</span>
                {dirty[path] && <span class="dot" role="img" aria-label="modifié" />}
              </button>
              <button type="button" class="btn ghost icon" aria-label={`Fermer ${path}`} title="Fermer" onClick={() => onClose(path)}>
                <Icon name="close" size={14} />
              </button>
            </div>
          ))}
        </div>
      )}
      {open.map((path) => (
        <Editor key={path} path={path} hidden={path !== active} narrow={narrow} anchor={anchor?.path === path ? anchor : null} onDirty={mark} onBack={onBack} />
      ))}
    </>
  );
}

function download(name: string, bytes: Uint8Array) {
  const url = URL.createObjectURL(new Blob([bytes as BlobPart], { type: "application/octet-stream" }));
  const link = document.createElement("a");
  link.href = url;
  link.download = name;
  document.body.append(link);
  link.click();
  link.remove();
  setTimeout(() => URL.revokeObjectURL(url), 10_000);
}

function Row({
  row,
  active,
  expanded,
  onToggle,
  onOpen,
  onRename,
  onError,
}: {
  row: FileRow;
  active: boolean;
  expanded: boolean;
  onToggle: (path: string) => void;
  onOpen: (path: string) => void;
  onRename: (path: string) => void;
  onError: (text: string) => void;
}) {
  const c = useController();
  const [sharing, setSharing] = useState(false);
  const menuID = `menu-${row.path.replace(/[^A-Za-z0-9_-]/g, "_")}`;

  const remove = async () => {
    const what = row.dir ? `le dossier « ${row.path} » et tout son contenu` : `le fichier « ${row.path} »`;
    if (!window.confirm(`Supprimer ${what} ?`)) return;
    try {
      await c.remove(row.path);
    } catch (err) {
      onError((err as Error).message);
    }
  };

  const save = async () => {
    try {
      // A folder comes as a zip of its last saved revision, made by the
      // server: an error of the server shows, it is not saved as a zip.
      if (row.dir) {
        download(`${row.name}.zip`, await c.api.exportFolder(row.path));
        return;
      }
      download(row.name, await c.readBytes(row.path));
    } catch (err) {
      onError((err as Error).message);
    }
  };

  const entries: MenuEntry[] = [
    {
      label: "Télécharger",
      icon: "download",
      title: row.dir ? "Un zip du dossier, tel que la dernière révision enregistrée le contient" : undefined,
      onSelect: () => void save(),
    },
    ...(c.sharing.file && !row.dir ? [{ label: "Partager", icon: "share" as const, title: "Un lien public vers une copie du fichier", disabled: row.unsaved || row.uploading !== undefined, onSelect: () => setSharing(true) }] : []),
    { label: "Renommer", icon: "pencil", disabled: !c.writer, onSelect: () => onRename(row.path) },
    { label: "Supprimer", icon: "trash", danger: true, disabled: !c.writer, onSelect: () => void remove() },
  ];
  const state = row.uploading !== undefined ? `envoi ${row.uploading} %` : row.unsaved ? "non enregistré" : "";

  return (
    <li class="file-row" data-active={active ? "true" : undefined} style={{ "--depth": row.depth }}>
      <button
        type="button"
        class="file-name"
        title={row.dir ? undefined : formatSize(row.size)}
        aria-expanded={row.dir ? expanded : undefined}
        aria-label={row.dir ? `Dossier ${row.path}` : `Ouvrir ${row.path}`}
        aria-current={active ? "true" : undefined}
        onClick={() => (row.dir ? onToggle(row.path) : onOpen(row.path))}
      >
        {/* The same room before a file, so that names line up. */}
        <span class="fold-mark" data-open={row.dir && expanded ? "true" : undefined}>
          {row.dir && <Icon name="chevron" size={14} />}
        </span>
        <Icon name={row.dir ? "folder" : "files"} />
        <span>{row.name}</span>
      </button>
      {state && <span class="tag warn">{state}</span>}
      {!row.dir && !state && <span class="file-size">{formatSize(row.size)}</span>}
      <Menu id={menuID} label={`Actions sur ${row.path}`} icon="more" entries={entries} small />
      {sharing && <ShareDialog target={{ kind: "file", path: row.path }} onClose={() => setSharing(false)} />}
    </li>
  );
}

export function Files({ active, onOpen }: { active: string | null; onOpen: (path: string) => void }) {
  const c = useController();
  const [form, setForm] = useState<FormMode | null>(null);
  const [error, setError] = useState("");
  const picker = useRef<HTMLInputElement>(null);
  const workspace = c.api.workspace;
  const [tree, setTree] = useState<TreeState>(() => loadTreeState(workspace));
  const expanded = new Set(tree.expanded);
  const all = c.files();
  const rows = visibleRows(all, expanded, tree.showHidden, active);
  const hasHidden = all.some((row) => isHidden(row.path));

  const update = (next: TreeState) => {
    setTree(next);
    saveTreeState(workspace, next);
  };
  const toggle = (path: string) =>
    update({ ...tree, expanded: expanded.has(path) ? tree.expanded.filter((p) => p !== path && !p.startsWith(path + "/")) : [...tree.expanded, path] });

  // The folders of a file that opens unfold, so that it stays in the list
  // once another file is open.
  useEffect(() => {
    if (!active) return;
    const missing = ancestors(active).filter((dir) => !expanded.has(dir));
    if (missing.length > 0) update({ ...tree, expanded: [...tree.expanded, ...missing] });
  }, [active]);

  const upload = async (event: Event) => {
    const input = event.target as HTMLInputElement;
    const files = [...(input.files ?? [])];
    input.value = "";
    setError("");
    for (const file of files) {
      const path = checkPath(file.name);
      if (!path) {
        setError(`Nom de fichier refusé : ${file.name}`);
        continue;
      }
      try {
        await c.upload(path, new Uint8Array(await file.arrayBuffer()));
      } catch (err) {
        setError(`${file.name} : ${(err as Error).message}`);
      }
    }
  };

  return (
    <section class="files" aria-labelledby="files-title">
      <div class="side-head">
        <h2 id="files-title">Fichiers</h2>
        <div class="side-actions">
          {c.workspace.synced && (
            <button
              type="button"
              class="btn ghost icon"
              disabled={!c.writer || c.syncing}
              aria-busy={c.syncing}
              onClick={() => void c.syncFolder()}
              aria-label="Synchroniser"
              title={`Synchroniser avec le dossier « ${c.workspace.folder} »`}
            >
              <span class={c.syncing ? "spin" : undefined}>
                <Icon name="sync" />
              </span>
            </button>
          )}
          <Menu
            id="files-add"
            label="Ajouter"
            icon="plus"
            entries={[
              { label: "Nouveau fichier", icon: "files", disabled: !c.writer, onSelect: () => setForm({ kind: "file" }) },
              { label: "Nouveau dossier", icon: "folderPlus", disabled: !c.writer, onSelect: () => setForm({ kind: "dir" }) },
              { label: "Importer", icon: "upload", title: "Importer des fichiers", disabled: !c.writer, onSelect: () => picker.current?.click() },
            ]}
          />
          <input ref={picker} type="file" multiple hidden onChange={upload} aria-hidden="true" tabIndex={-1} />
          <Menu
            id="files-more"
            label="Autres actions sur les fichiers"
            icon="more"
            entries={[
              { label: "Exporter en zip", icon: "download", title: "La dernière révision enregistrée", href: `${c.api.base}/export.zip`, download: true },
              ...(hasHidden
                ? [
                    {
                      label: "Afficher les fichiers cachés",
                      icon: "eye" as const,
                      title: "Les fichiers et dossiers dont le nom commence par un point",
                      pressed: tree.showHidden,
                      onSelect: () => update({ ...tree, showHidden: !tree.showHidden }),
                    },
                  ]
                : []),
            ]}
          />
        </div>
      </div>
      {form && <PathForm mode={form} onDone={() => setForm(null)} />}
      {error && (
        <p class="notice danger side-note" role="alert">
          {error}
        </p>
      )}
      {all.length === 0 ? (
        <p class="muted empty">Ce workspace ne contient aucun fichier.</p>
      ) : rows.length === 0 ? (
        <p class="muted empty">Ce workspace ne contient que des fichiers cachés.</p>
      ) : (
        <ul class="file-list" aria-label="Fichiers du workspace">
          {rows.map((row) => (
            <Row
              key={row.path}
              row={row}
              active={row.path === active}
              expanded={expanded.has(row.path) || (!!active && active.startsWith(row.path + "/"))}
              onToggle={toggle}
              onOpen={onOpen}
              onRename={(from) => setForm({ kind: "rename", from })}
              onError={setError}
            />
          ))}
        </ul>
      )}
    </section>
  );
}
