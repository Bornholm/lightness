# Web extensions

A web extension adds several kinds of contributions to the workspace application:

- tools for the agent,
- requests shown in the conversation (a multiple-choice question, a form, a diagram),
- panels, menu entries and actions,
- message renderers,
- a strategy to summarize the conversation,
- file viewers,
- instructions for the agent.

It runs in the user's browser, in an isolated frame. It acts only through an API that the application controls.

This document is for administrators. To write an extension, read [sdk/extension/README.md](../sdk/extension/README.md).

## Packages

You distribute an extension as a zip archive. The archive holds `manifest.json` at its root, the HTML entry page and its files. The reference extensions (`qcm`, `form`, `diagram`) and the `rating` example are built with the SDK.

```sh
make extensions
ls dist/extensions
```

The server rejects a package that breaks any of these rules.

- At most 8 MB, compressed and uncompressed, and at most 256 files.
- Clean relative paths, with no `..` and no `\`.
- A readable manifest, with no unknown field.
- An identifier of 2 to 32 characters, lowercase letters and digits, starting with a letter.
- A version of the form `1.2.3`, with an optional suffix (`1.2.3-beta.1`).
- SDK version `"1"`, the only one the server speaks.
- An `.html` entry page present in the package.
- Known capabilities, each declared once.
- Viewers with lowercase suffixes that start with a dot, at most 16 per viewer.
- Instructions of at most 4,000 characters, and at most 4 context files, as clean relative workspace paths.
- For each contribution, the capability that allows it. For example, a manifest that contributes a tool without requesting `tools` is rejected, not truncated.

## Capabilities

An extension gets only the capabilities that the administrator approved. The application rejects any request from an extension that lacks the capability. It never calls an extension for a contribution the extension has no right to provide.

| Capability | What it allows |
|---|---|
| `tools` | Offer the agent tools that run in the extension's frame. |
| `interactions` | Show requests in the conversation and answer them. |
| `compaction` | Summarize the conversation when the context grows too long. |
| `panels` | Add panels. |
| `menus` | Add menu entries. |
| `actions` | Add actions to the bar. |
| `renderers` | Customize how messages and tool results are displayed. |
| `files.read` | Read and list workspace files. |
| `files.write` | Write to workspace files. |
| `conversation.read` | Read the conversation's messages. |
| `viewers` | Display files with given suffixes in the editor, for example `.pdf`. |
| `preview` | Get an address where the server serves the workspace's published files, for a preview. |
| `context` | Add fixed text and the content of workspace files to the agent's instructions. |
| `collections.read` | Read the collections of files the instance holds, among those the role of the person may use. See [Collections](#collections). |
| `render` | Have the server take a screenshot of a published page, or print it to PDF, and write the result in the workspace. See [Rendering pages](#rendering-pages). |
| `commands` | Answer commands of the conversation that the user types after `/`. The extension returns a notice for the user, or a text sent to the agent as the user's message. |

## Built-in extensions

The server ships three extensions. `pdf` is a PDF reader, `html` previews HTML pages, and `memory` gives the agent a memory. With `/remember <fact>`, the user asks the agent to save a memory. `pdf` also gives the agent `pdf_read`, which returns the text of the pages of a PDF and the colours its shapes and its text use, most used first: `read_file` and the shell read text only. A long document takes several calls, by ranges of pages. At each start, the server installs the version carried by the binary and approves its capabilities. These extensions work with no action from the administrator.

A role uses them without naming them in its policy. You have three ways to remove them.

- "Désactiver" ("Disable") in `/admin/extensions` turns the extension off for everyone. It stays disabled across restarts, even when a new version arrives.
- A deny rule in the policy of a role or of the instance, family `extensions`, removes it from that role or from all roles.
- `LIGHTNESS_DEFAULT_EXTENSIONS=false` stops the server from installing them. The ones already installed become ordinary extensions, which each role must allow.

"Supprimer" ("Delete") is not enough. The server reinstalls the extension at the next start. A workspace template that restricts extensions also applies to these ones.

## The design extension

`design` gives the agent methods to build designed deliverables, such as landing pages, dashboards, reports, prototypes and slide decks, and design systems to build them with. It is not built in: install `dist/extensions/design.zip`, approve its capabilities and allow it to the roles that use it. It brings the logic of [eskiss](https://forge.cadoles.com/wpetit/eskiss) into the workspace.

It holds no content of its own. It reads the [collections](#collections) of kind `design`, in one of two layouts:

- the layout of the [OpenDesign](https://github.com/nexu-io/open-design) repository, recognized by its `plugins/_official/` directory,
- a repository of eskiss plugins: directories with a `SKILL.md` and an optional `eskiss.yaml`, design systems as `design-systems/<id>/DESIGN.md`, craft rules as `craft/<rule>.md`.

```sh
git clone --depth 1 https://github.com/nexu-io/open-design "$LIGHTNESS_DEFINITIONS_DIR/collections/opendesign"
printf 'name: OpenDesign\nkind: design\n' > "$LIGHTNESS_DEFINITIONS_DIR/collections/opendesign.yaml"
```

Then synchronize the definitions, turn the collection on and allow it in the policy of the roles, family "Collections". Each plugin and each design system keeps its own licence, which `design_show` gives.

The agent gets six tools. `design_search` lists the plugins and the design systems that match words. `design_show` describes one. `design_use` writes the method of a plugin, the design system and the craft rules under `.design/` in the workspace, and returns the brief the agent follows, `.design/BRIEF.md`. The agent writes the deliverable at the root of the workspace, and the HTML preview shows it.

`design_create` starts a design system of the workspace, when the user asks for one, from a brand charter for example. It writes a design system of the collections as a reference of the format, and the craft rules, under `.design/`, and returns the brief: read the sources (`pdf_read` for a PDF), ask what they leave open, then write `DESIGN.md`, `tokens.css`, `components.html`, `manifest.json` and `USAGE.md` under `design-systems/<id>/`. The brief asks for the contrast ratios of the palette. Once written, the design system of the workspace joins the catalogue, ahead of the collections: `design_use` and the panel take it like the others.

`design_screenshot` lets the agent check what it built. For an HTML page or an SVG picture, the server renders the saved files in a browser, a window of 1,280×800 pixels by default or the whole page; this needs a [rendering service](operations.md#rendering-pages) and the `render` capability. For a PDF, the extension draws the page itself with pdf.js, without the server. The PNG goes under `.design/screenshots/`, and back to the agent as an image of its result: a model that accepts images sees it. `design_pdf` prints an HTML page to PDF with the same service, at the paper size of the page's `@page` rule or at a size the agent names. The instructions of the extension ask the agent to capture a page after changing it, and to write a page meant for print before calling `design_pdf`.

The panel "Design" lists the design systems and lets the person choose the one of the workspace, kept in `.design/settings.json`. `design_use` applies it unless the request names another.

What to know:

- A plugin that generates images, video or audio is not offered: the extension has no media generator.
- The preview has no network. The brief tells the agent to load nothing from another site. A method that relies on a remote font or script gives a page that renders without it.
- `design_use` writes text files only, 300 files and 6 MiB at most. It leaves out images and fonts, and says how many files it left out.
- It does not replace a file of `.design/` the person changed, unless the agent passes `force`.
- The extension reads the collections again at each load of the page, in a few requests. With the whole OpenDesign repository, the first tool call of a session takes a few seconds.

## Install and approve

A package placed in the [definitions directory](operations.md#extensions) installs at the next synchronization, and its manifest there can approve it. Otherwise, all steps happen in `/admin/extensions`.

1. Upload the package with the "Installer une version" ("Install a version") form. The extension appears with its capabilities and the state "En attente d'approbation" ("Pending approval").
2. Review the requested capabilities, then click "Approuver ces capacités" ("Approve these capabilities"). The approval covers all requested capabilities at once.
3. Allow the extension in the policy of the relevant roles, family `extensions`, by its identifier. Without this step, nobody sees it.

An approved and allowed extension loads the next time a workspace opens.

### Update

Installing a package with the same identifier replaces the installed version. Only one version exists at a time.

- If the new version requests no new capability, it keeps the state of the previous one, approved or disabled.
- If it requests a new capability, it goes back to pending. Until you approve it, it does not run at all, not even with the capabilities of the old version.
- A capability that the new version drops is lost. Requesting it again later counts as a new request.

The priority carries over from one version to the next. The server records the package's SHA-256 digest, and the page shows its first characters.

### Disable, re-enable, delete

- "Désactiver" turns the extension off for all roles, whatever the policies say.
- To re-enable a disabled extension, click "Approuver ces capacités".
- "Supprimer" removes the extension and its files. The requests it displayed stay in the conversations, rendered by the core.

### Priority

A panel can target an exclusive slot, which only one extension occupies. When several approved extensions request the slot, the highest priority wins. The priority is an integer from -1000 to 1000. The page flags each contested slot, with the extension that holds it and the ones it pushes aside.

The priority also decides which extension summarizes the conversation when several have the `compaction` capability.

### Activation by role

You set which roles can use an extension in the policies, as for any resource (see [operations.md](operations.md#roles-and-policies)). An extension is active for a person if it is approved, allowed by the policy of the person's role and not denied by the instance policy. A workspace template can restrict it further.

An extension's tools come with it. The agent sees them as `<extension>_<tool>`, for example `qcm_ask`. They depend on the `extensions` family and on the approved capabilities, not on the `tools` family, which governs only the core tools.

## Isolation model

### A frame without an origin

Each extension runs in `<iframe sandbox="allow-scripts">` elements, without `allow-same-origin`. The frame has an opaque origin. It cannot see the application document, its cookies, the CSRF token or the instance's browser storage. It sends no session cookie.

The application creates one hidden frame per extension for tools, menus, actions and summaries. It also creates one frame per displayed item, whether a conversation request, a panel or a renderer. A frame that fails takes down only its own block.

### Files served under a strict policy

The server serves an extension's files at `/ext/<identifier>/<package digest>/<path>`, and only when the extension is approved. The digest in the address guarantees that a frame never runs a mix of two versions. These files are public, with no session, because a frame without an origin cannot present a cookie. They are code files approved by the administrator, with no user data. They are cached for one year, as immutable files.

Each file carries this content security policy.

```
Content-Security-Policy: sandbox allow-scripts; default-src 'none'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; font-src 'self' data:; connect-src 'none'; form-action 'none'; base-uri 'none'; frame-ancestors 'self'
```

`connect-src 'none'` blocks all network access, including to the instance. `sandbox allow-scripts` enforces isolation even if the page is opened outside its frame. The frame cannot submit a form or load a third-party script.

### A mediated API

The extension and the application exchange messages through `postMessage`, using protocol version 1. The application handles only messages from frames it created. It checks the capability of each request before running it.

| Request from the extension | Capability |
|---|---|
| `files.read`, `files.list`, `files.readBytes` | `files.read` |
| `files.preview` | `preview` |
| `render.screenshot`, `render.pdf` | `render` |
| `files.write`, `files.writeBytes` | `files.write` |
| `conversation.read` | `conversation.read` |
| `collections.list`, `collections.files`, `collections.read` | `collections.read` |
| `interaction.answer`, `interaction.cancel` | `interactions`, and only from the frame of that request |

| Call from the application | Capability |
|---|---|
| `tool` | `tools` |
| `compaction` | `compaction` |
| `action`, `menu` | `actions`, `menus` |
| `command` | `commands` |

The context handed to the extension at the handshake carries the interface theme, `light` or `dark`. The application sends a `theme` event when it changes. The SDK then sets `data-theme` and `color-scheme` on the frame's root element. An extension that declares its colors with `light-dark()` follows the theme with no extra code. An extension that ignores the theme stays readable, because the browser paints an opaque background behind a frame whose color scheme differs from the page's.

`files.readBytes` returns a file's content in base64, up to 16 MiB. Above that, the application rejects the read with the code `too_large`. `files.writeBytes` writes bytes given in base64, 16 MiB at most, under the same rules as `files.write`.

A tool answers with text, or with an object `{ content, status, images }`. `images` lists up to 4 paths of PNG, JPEG or WebP pictures of the workspace, 5 MiB at most each, such as a screenshot the tool just wrote. The application publishes the tool's writes before it sends the result, and the server keeps the version of each picture. A model that accepts images sees the 4 latest pictures of the conversation. Any other model gets each path and a note saying it does not see images. Naming a picture needs no capability: the agent reads every file of the workspace anyway, and the picture goes only to the model the person chose. The administrator sets this per model, in « Fournisseurs LLM », and for the models a provider discovers.

An extension's writes go through the guard of the WebAssembly module, with the actor `plugin`. The guard modifies an existing file only if the agent has read its current version. The writes are then published to the server like any change, with the server's rights and quota checks. A single read or write is limited to 4,194,304 characters.

The server keeps its own checks. A request is born on the server, when the model calls a tool of kind `interaction`. The server computes the response schema at that moment, from the manifest and the call's arguments. The browser therefore never supplies the schema that checks it. The server validates the response against this schema, and a second submission receives the result of the first. The server accepts a summary proposed by an extension only if three conditions hold. The extension is active, it is approved for `compaction`, and the summary passes the size and cut checks. Otherwise the server falls back to its native strategy.

The login, security and administration pages are server-rendered pages. No extension appears on them.

### File viewers

An extension with the `viewers` capability declares viewers, each with an identifier, a title and file suffixes. When the user opens a file whose name ends with one of these suffixes, ignoring case, the editor tab shows the extension's frame instead of the text. For a text file, an "Aperçu" ("Preview") button and a "Source" button switch between the two. The preview opens first. For a binary file, the frame replaces the message "Ce fichier n'est pas du texte" ("This file is not text").

The frame fills the editor area. The application sends it the `file` event when the file changes in the tab and when a revision is published. If several extensions declare the same suffix, the highest priority wins, as for exclusive slots. A viewer that does not respond within 5 seconds gives way to the editor's usual behavior.

The panels of an extension with `files.read` receive the `files` event at each published revision, so they can reload what they display.

### Collections

A collection is a tree of files the instance holds for the extensions: design systems, document models, reference data. The administrator puts it in the [definitions directory](operations.md#definitions-directory) and turns it on. The server knows nothing of what a collection holds. An extension gives it a purpose.

An extension with the `collections.read` capability lists the collections, lists the files of one and reads them. It never writes to one. A request reads 256 files and 16 MiB at most, and a file of 4 MiB at most. The SDK asks again for what a request left out. A collection has an optional `kind`, a label such as `design` by which an extension recognizes the collections meant for it. It is written like a key: lower case letters, digits, `-` and `_`.

The server answers for a collection only when all of these hold:

- an administrator turned the collection on,
- the policy of the person's role allows it, in the family "Collections",
- an extension active for the person in this workspace has the capability.

The server serves the files from the directory as they are when asked for, without following links and without what git keeps in `.git`. A collection whose manifest is wrong is not served, and the administration says why. The others are.

### Preview of published files

An extension with the `preview` capability requests the address of a workspace file through `files.preview`. The application gets a preview token from the server and returns the address `/preview/<token>/<path>`. The server serves the files of the latest published revision there. Relative links in an HTML page, to its stylesheets, images, scripts or other pages, work without rewriting. An address that ends with `/` serves the folder's `index.html` file.

- The token is random, bound to the person and the workspace, and valid for one hour. The server keeps tokens in memory, and a restart revokes them all. The application reuses the same token while it stays valid.
- The server issues a token only if an extension active for the person has the `preview` capability.
- On each request, the server checks the person's rights on the workspace again. It checks membership, the role's policy, the storage location and that the extension is still active. An unknown or expired token, lost rights and a missing file all get the same 404 response.
- The token appears in no server log.

Each preview response carries this policy, with `X-Content-Type-Options: nosniff`, `Cache-Control: no-store` and `Referrer-Policy: no-referrer`.

```
Content-Security-Policy: sandbox allow-scripts; default-src 'self' 'unsafe-inline' data: blob:; connect-src 'none'; form-action 'none'
```

The displayed page runs its scripts, but without an origin. It reads no cookie and no application document, reaches no network and submits no form. The files of an extension with the `preview` capability are served with `frame-src 'self'` in addition to their usual policy. The preview frame therefore cannot navigate outside the instance, which closes data exfiltration through a redirect.

The preview does not carry `frame-ancestors`. Its parent is the extension's frame, which has no origin, and no value of this directive accepts such a parent. A page that knows the address can therefore frame it, but cannot read anything in it. The token in the address is the only access. It expires after one hour and appears in no log.

### Rendering pages

An extension with the `render` capability asks the server for a screenshot or a PDF of an HTML page or an SVG picture of the workspace, with `render.screenshot` or `render.pdf`. The SDK offers them as `render.screenshot(path, output, { width, height, full_page })` and `render.pdf(path, output, { paper, landscape })`. The application publishes the pending changes, calls `POST /api/workspaces/{id}/render`, then writes the PNG or the PDF at `output` with the actor `plugin`. A screenshot written there can go back to the agent in the `images` of a tool result.

The server loads the page in a browser outside the instance, a Gotenberg service, through a preview address with a token issued for this rendering alone. It refuses when no extension active for the person has the `render` capability, and answers 503 `render_unavailable` when the instance has no rendering service. [operations.md](operations.md#rendering-pages) explains how to set one up.

### Instructions for the agent

An extension with the `context` capability can declare `instructions` and `context_files`. `instructions` is a fixed text of at most 4,000 characters. `context_files` lists up to 4 workspace files. For each person for whom the extension is active, the server adds this text to the agent's instructions, after `AGENTS.md`. It then adds the published content of each file, at most 16 KiB per file. The server truncates a longer file and adds a note. For a missing file, it tells the agent that the file does not exist. A path that is a directory adds nothing. Each extension's text appears under a heading that names the extension.

These additions guide the agent without granting it any right, like `AGENTS.md` and skills. Review the instructions and the file list before you approve. The administration page shows them with the capabilities.

### Timeouts

- A displayed frame has 5 seconds to report that it rendered its content. After that, the core renders the block itself.
- A call from the application to an extension times out after 30 seconds.
- An extension has 20 seconds to propose a summary. Otherwise the server applies its native strategy.

## Fallback rendering

A request shown in the conversation belongs to the core, not to the extension. The database stores it with its arguments, its response schema and its state. It therefore survives an extension that is missing, disabled, deleted, stripped of the `interactions` capability or unresponsive.

In these cases, the core displays the request itself, with the reason for the fallback. The fallback shows:

- A summary of the request, taken from its `question`, `title`, `text` or `description` fields.
- The request data, as JSON.
- The expected response format, when the request expects a response.
- A field to answer in JSON, when the request expects a response. The server validates this answer like a response from the extension.
- The recorded response, once given.

The user can always cancel a pending request with "Annuler la demande" ("Cancel the request"), and the turn resumes with no response. The user can also stop the turn. When a panel's frame fails, the application shows its default content in its place, when it has one.
