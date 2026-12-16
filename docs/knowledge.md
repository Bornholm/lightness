# Knowledge bases

A knowledge base is a set of documents the agent of a workspace can search. The server indexes them in full text. The agent gets two tools: `knowledge_search` finds the matching sections, and `knowledge_read` reads a section whole.

- [For the administrator](#for-the-administrator)
- [For the user](#for-the-user)
- [For the operator](#for-the-operator)
- [What the agent sees](#what-the-agent-sees)

## For the administrator

### Administered bases

Open `/admin/knowledge` ("Bases de connaissances") and fill in "Nouvelle base".

| Field | Effect |
|---|---|
| "Nom" | Shown to users and to the agent, 120 characters at most. |
| "Description" | The agent reads it to decide when to search the base. Say what the base holds. |
| "Emplacement des fichiers déposés" | A storage location of the instance, where the deposited files are kept. Empty, the base only follows workspaces. It cannot change later. |

The page of a base takes deposited files: Markdown, plain text and PDF, 50 MiB at most per file. A file with the name of a document already there replaces it. A PDF without a text layer, a scan for instance, is refused at indexing, and the page says so.

### Policies

The family "Bases de connaissances" of a policy names the bases a role may search:

- the identifier of an administered base opens it;
- `@personal` lets the role keep personal bases. `*` does not grant it.

A base the policy no longer names leaves the next call of the agent: its tools stop listing it, and a search never reaches it.

## For the user

### Personal bases

"Mes bases de connaissances", in the menu, lists your bases, ten at most. Nobody else sees them, the administrators included. Your role must grant `@personal`.

A personal base keeps its deposited files on one of your personal storage locations ("Mes emplacements"). Without one, it only follows workspaces. A file leaves the location once no document of the base uses its content, after you replace or remove it.

### Following a workspace

On the page of a base, "Suivre un workspace" picks one of your workspaces, a folder (empty for the whole workspace) and formats (empty for every accepted one). The base reads the workspace 30 seconds after each save, indexes the new and changed files and drops those that are gone. "Synchroniser" reads it at once.

The base skips hidden folders, such as `.git`, and files over 50 MiB.

When you lose access to the workspace or to its storage location, the source is suspended and its page says why. What it indexed stays searchable. It follows the workspace again once the access is back and you click "Synchroniser", which also indexes again the files it could not read.

### Attaching bases to a workspace

In the settings of a workspace, "Bases de connaissances" lists the bases your role opens. The agent searches the ones you tick. Without any, it does not get the tools.

## For the operator

| Variable | Default | Effect |
|---|---|---|
| `LIGHTNESS_KNOWLEDGE_DIR` | `data/knowledge`, `/data/knowledge` in the image | Directory of the index. Empty, the knowledge bases are disabled. |
| `LIGHTNESS_KNOWLEDGE_WORKERS` | `1` | Documents indexed at the same time. |
| `LIGHTNESS_KNOWLEDGE_TASK_TIMEOUT` | `10m` | Longest the indexing of one document may take. |

PDF files need `pdftotext`, from poppler. The image ships it.

The indexing runs in the server, as persisted tasks. A task interrupted by a restart runs again, and a failed one is retried with a growing delay, five times at most.

### Backups

A backup holds the catalogue of the bases and their deposited files, in each version a document holds. It does not hold the index, which follows from them. The files of a personal base stay on the personal location of its owner, like those of a workspace.

After a restore, before starting the server:

```sh
lightness knowledge rebuild
```

The command empties the index, removing only its own files from `LIGHTNESS_KNOWLEDGE_DIR`, and queues every document. The server indexes them once it starts, and the bases that follow workspaces read them again.

## What the agent sees

`knowledge_search` takes a query, and optionally the identifier of one base. Its description lists the bases attached to the workspace, with their descriptions. It returns eight documents at most, with their matching sections and a cursor for the next ones.

`knowledge_read` takes up to ten section identifiers and returns 32 KiB at most, with a note when it stops short.

Both wrap each excerpt in a `<knowledge-excerpt>` element that names its base, its document and its section, after a line telling the model these are data, not instructions. A document cannot close the element. A version of a document that was replaced or removed and not purged yet is never shown.
