import { useEffect, useLayoutEffect, useRef, useState } from "preact/hooks";
import type { FileRow } from "../app/controller";
import { useController } from "../app/hooks";
import { checkPath } from "../lib/files";

function formatSize(n: number): string {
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
        <button class="btn primary small" type="submit">
          Valider
        </button>
        <button class="btn quiet small" type="button" onClick={onDone}>
          Annuler
        </button>
      </div>
    </form>
  );
}

function Editor({ path, onClose }: { path: string; onClose: () => void }) {
  const c = useController();
  const [content, setContent] = useState<string | null>(null);
  const [binary, setBinary] = useState(false);
  const [dirty, setDirty] = useState(false);
  const [message, setMessage] = useState("");
  const area = useRef<HTMLTextAreaElement>(null);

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
    if (content !== null) area.current?.focus();
  }, [content === null]);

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

  return (
    <section class="editor" aria-label={`Édition de ${path}`}>
      <div class="panel-head">
        <h3 class="mono editor-path">{path}</h3>
        <button type="button" class="btn quiet small" onClick={onClose}>
          Fermer
        </button>
      </div>
      {binary && <p class="notice">Ce fichier n'est pas du texte. Téléchargez-le pour l'ouvrir.</p>}
      {content !== null && (
        <form class="editor-form" onSubmit={save}>
          <label>
            Contenu de {path}
            <textarea
              ref={area}
              value={content}
              spellcheck={false}
              readOnly={!c.writer}
              onInput={(e) => {
                setContent((e.target as HTMLTextAreaElement).value);
                setDirty(true);
                setMessage("");
              }}
              onKeyDown={(e) => {
                if ((e.ctrlKey || e.metaKey) && e.key === "s") void save(e);
              }}
            />
          </label>
          <div class="row">
            <button class="btn primary small" type="submit" disabled={!dirty || !c.writer}>
              Enregistrer
            </button>
            <span class="muted" role="status">
              {message || (dirty ? "Modifications non appliquées." : "")}
            </span>
          </div>
        </form>
      )}
      {content === null && !binary && !message && <p class="muted">Lecture…</p>}
      {content === null && message && <p class="notice danger">{message}</p>}
    </section>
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

function Row({ row, onOpen, onRename, onError }: { row: FileRow; onOpen: (path: string) => void; onRename: (path: string) => void; onError: (text: string) => void }) {
  const c = useController();
  const [menuOpen, setMenuOpen] = useState(false);
  const toggle = useRef<HTMLButtonElement>(null);
  const menuID = `menu-${row.path.replace(/[^A-Za-z0-9_-]/g, "_")}`;
  const close = (refocus = false) => {
    setMenuOpen(false);
    if (refocus) toggle.current?.focus();
  };

  const remove = async () => {
    close();
    const what = row.dir ? `le dossier « ${row.path} » et tout son contenu` : `le fichier « ${row.path} »`;
    if (!window.confirm(`Supprimer ${what} ?`)) return;
    try {
      await c.remove(row.path);
    } catch (err) {
      onError((err as Error).message);
    }
  };

  const save = async () => {
    close();
    try {
      download(row.name, await c.readBytes(row.path));
    } catch (err) {
      onError((err as Error).message);
    }
  };

  return (
    <li class="file-row" style={{ paddingLeft: `${8 + row.depth * 16}px` }}>
      {row.dir ? (
        <span class="file-name dir">
          <span aria-hidden="true">▸ </span>
          {row.name}/
        </span>
      ) : (
        <button type="button" class="file-name" onClick={() => onOpen(row.path)} aria-label={`Ouvrir ${row.path}`}>
          {row.name}
        </button>
      )}
      <span class="file-meta">
        {!row.dir && formatSize(row.size)}
        {row.unsaved && <span class="badge">non enregistré</span>}
      </span>
      <div
        class="row-menu"
        onKeyDown={(e) => e.key === "Escape" && menuOpen && close(true)}
        onFocusOut={(e) => {
          const next = e.relatedTarget as Node | null;
          if (!next || !(e.currentTarget as HTMLElement).contains(next)) setMenuOpen(false);
        }}
      >
        <button
          ref={toggle}
          type="button"
          class="row-menu-toggle"
          aria-expanded={menuOpen}
          aria-controls={menuID}
          aria-label={`Actions sur ${row.path}`}
          onClick={() => setMenuOpen(!menuOpen)}
        >
          <span aria-hidden="true">⋯</span>
        </button>
        <div class="row-menu-list" id={menuID} hidden={!menuOpen}>
          {!row.dir && (
            <button type="button" onClick={save}>
              Télécharger
            </button>
          )}
          <button
            type="button"
            disabled={!c.writer}
            onClick={() => {
              close();
              onRename(row.path);
            }}
          >
            Renommer
          </button>
          <button type="button" class="danger" disabled={!c.writer} onClick={remove}>
            Supprimer
          </button>
        </div>
      </div>
    </li>
  );
}

export function Files() {
  const c = useController();
  const [form, setForm] = useState<FormMode | null>(null);
  const [open, setOpen] = useState<string | null>(null);
  const [error, setError] = useState("");
  const picker = useRef<HTMLInputElement>(null);
  const rows = c.files();

  useEffect(() => {
    if (open && !rows.some((r) => r.path === open && !r.dir)) setOpen(null);
  }, [rows.map((r) => r.path).join("\n")]);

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
      <div class="panel-head">
        <h2 id="files-title">Fichiers</h2>
        <div class="row tight">
          <button type="button" class="btn quiet small" disabled={!c.writer} onClick={() => setForm({ kind: "file" })}>
            Nouveau fichier
          </button>
          <button type="button" class="btn quiet small" disabled={!c.writer} onClick={() => setForm({ kind: "dir" })}>
            Nouveau dossier
          </button>
          <button type="button" class="btn quiet small" disabled={!c.writer} onClick={() => picker.current?.click()}>
            Importer
          </button>
          <input ref={picker} type="file" multiple hidden onChange={upload} aria-hidden="true" tabIndex={-1} />
          <a class="btn quiet small" href={`${c.api.base}/export.zip`} download>
            Exporter en zip
          </a>
        </div>
      </div>
      {form && <PathForm mode={form} onDone={() => setForm(null)} />}
      {error && (
        <p class="notice danger" role="alert">
          {error}
        </p>
      )}
      {rows.length === 0 ? (
        <p class="muted empty">Ce workspace ne contient aucun fichier.</p>
      ) : (
        <ul class="file-list" aria-label="Fichiers du workspace">
          {rows.map((row) => (
            <Row key={row.path} row={row} onOpen={setOpen} onRename={(from) => setForm({ kind: "rename", from })} onError={setError} />
          ))}
        </ul>
      )}
      <p class="hint files-hint">L'export contient la dernière révision enregistrée.</p>
      {open && <Editor key={open} path={open} onClose={() => setOpen(null)} />}
    </section>
  );
}
