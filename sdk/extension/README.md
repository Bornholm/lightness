# @lightness/extension-sdk

The public SDK for lightness web extensions. An extension runs in an isolated frame (`<iframe sandbox="allow-scripts">`, without `allow-same-origin`). The frame has an opaque origin, no cookie, no access to the application document and no network. Everything the extension does goes through messages that the host checks. This module wraps that protocol.

To build it, run `npm install && npm run build`, or `make sdk-extension` at the repository root. The build produces `dist/index.js`, an ESM module with no dependency, and its types. An extension ships it in its package, for example as `lightness-sdk.js`.

## Package

A package is a zip archive with `manifest.json` at its root, the entry page and its files. For example:

```json
{
  "id": "qcm",
  "name": "QCM",
  "version": "1.0.0",
  "sdk": "1",
  "entry": "index.html",
  "capabilities": ["interactions"],
  "contributions": {
    "tools": [
      {
        "name": "ask",
        "kind": "interaction",
        "blocking": true,
        "description": "…",
        "parameters": { "type": "object", "properties": { "choices": { "type": "array" } } },
        "response_schema": { "type": "object", "properties": { "selected": { "items": { "enum": { "$args": "/choices/*/id" } } } } }
      }
    ]
  }
}
```

- `id` has 2 to 32 characters, lowercase letters and digits. The model sees the tools as `<id>_<tool>`.
- `tools[].kind` is `local` or `interaction`. A `local` tool runs in the extension's frame and needs the `tools` capability. An `interaction` tool is a request shown in the conversation and needs the `interactions` capability. A `blocking` interaction makes the turn wait, and must state which schema the response follows. It uses either `response_schema`, where `{"$args": "/path/*/x"}` is replaced by the values found in the call's arguments, or `response_schema_from`, the path of an argument that holds the schema itself.
- `panels`, `menus` and `actions` take `{ id, title, slot?, exclusive? }`. The panel slots are `files` and `terminal`, which belong to the core and which an `exclusive` panel replaces, and `side`, a free slot and the default. When several extensions request an exclusive slot, it goes to the highest priority, which you set in the administration.
- `commands` takes `[{ "name": "remember", "description": "…", "hint": "<texte>" }]` and needs the `commands` capability: commands of the conversation, typed after `/`. A name is lowercase letters, digits, `-` and `_`, starting with a letter. `help`, `compact` and `reset` belong to the server. 16 commands at most. A command of the workspace or of the directory of definitions with the same name comes first.
- `renderers` takes `[{ "tool": "write_file" }]` or `[{ "role": "assistant" }]`, to display a tool result or a message in another way.
- `compaction: true` makes the extension summarize the older part of the conversation.
- `viewers` takes `[{ "id": "pdf", "title": "PDF", "suffixes": [".pdf"] }]` and needs the `viewers` capability. The editor opens files whose name ends with one of the suffixes in the extension's frame, ignoring case. A suffix is lowercase and starts with a dot. If several extensions declare the same suffix, the highest priority wins.
- `instructions` is a text of at most 4,000 characters, added to the agent's instructions after `AGENTS.md`. It needs the `context` capability.
- `context_files` lists up to 4 relative workspace paths, such as `["MEMORY.md"]`. The server adds the published content of each file to the agent's instructions, at most 16 KiB per file. It tells the agent when a file does not exist, so the agent does not look for it. A path that is a directory adds nothing. It needs the `context` capability. These texts guide the agent without granting it any right.

The server serves the files with a CSP that blocks all network access and all inline scripts. Each script is a file, loaded with `<script type="module" src="…">`. No CDN, no remote font.

The administrator installs the package (`/admin/extensions`) and approves its capabilities. A role's policy then allows it (`extensions.allow`). A version that requests a new capability goes through approval again.

## Capabilities

| Capability | What it allows |
| --- | --- |
| `interactions` | render and close the requests of its `interaction` tools |
| `tools` | handle its `local` tools |
| `compaction` | propose a summary of the conversation |
| `panels`, `menus`, `actions` | its panels, menu entries and bar actions |
| `renderers` | its renderers for tool results and messages |
| `files.read` | read and list workspace files |
| `files.write` | write a file, with the origin `plugin`. The agent must have read the current version of an existing file. |
| `conversation.read` | read the conversation's messages |
| `collections.read` | read the collections of files of the instance |
| `commands` | answer its commands of the conversation |
| `viewers` | its file viewers in the editor |
| `preview` | get the preview address of a published file with `files.preview` |
| `context` | its `instructions` and `context_files` in the agent's instructions |

A call whose capability was not approved is rejected with the code `capability_denied`.

## API

```js
import { connect } from "./lightness-sdk.js";

const lightness = await connect();
lightness.context.mode; // "background" | "interaction" | "panel" | "renderer" | "viewer"

// A conversation request. render is called back on each change
// (response accepted, cancellation, response rejected). It redraws everything.
lightness.onInteraction("ask", (interaction, view) => {
  // interaction.request, interaction.status, interaction.response, view.error
});
await lightness.answer({ selected: ["pdf"] }); // rejects with the code invalid_response if the server refuses
await lightness.cancel();

lightness.registerTool("count", async (args) => ({ content: "3" }));
lightness.onCompaction(async (request) => "résumé…");
lightness.panel("notes", (panel) => { /* draws the panel */ });
lightness.renderer("write_file", (data) => { /* data.call, data.result */ });
lightness.onAction("export", async () => ({ notice: "Exporté." }));
lightness.onMenu("aide", () => {});
// /remember <args>: { notice } is shown to the user, { prompt } is sent to
// the agent as the user's message.
lightness.onCommand("remember", (args) => ({ prompt: `Remember: ${args}` }));
// A viewer. render is called when the file opens, then on each
// file event, when the file changes or a revision is published.
lightness.viewer("pdf", async (file) => {
  const bytes = await lightness.files.readBytes(file.path); // Uint8Array, 16 MiB at most
});

await lightness.files.read("notes.md");
await lightness.files.list("docs");
await lightness.files.write("notes.md", "…");
await lightness.files.preview("site/index.html"); // "/preview/<token>/site/index.html"
lightness.files.onChange(() => { /* a panel reloads its files after each publication */ });
await lightness.conversation.read();

// The collections of files of the instance, read-only (collections.read).
const collections = await lightness.collections.list(); // [{ key, name, description, kind }]
const { files } = await lightness.collections.files("opendesign"); // [{ path, size }]
const [file] = await lightness.collections.read("opendesign", ["README.md"]); // { path, text | base64 | empty | error }

lightness.resize(); // the frame height also follows the document on its own
```

The same entry file serves all of the extension's frames. There is one hidden background frame (tools, compaction, menus, actions, commands) and one frame per displayed item (each request, each panel, each renderer). Register all handlers at load time. The SDK calls only the ones that concern the frame.

A displayed frame must render its content within 5 seconds. Otherwise the core displays the request itself (fallback rendering) and offers to cancel it. When a viewer misses this deadline, the editor displays the file as it would without an extension.

A viewer fills the editor area. It does not request a height, and the SDK sends none in `viewer` mode.

`files.preview` returns an address relative to the instance root, under which the server serves the latest published revision of the workspace. Open it in an `<iframe sandbox="allow-scripts">`, where the page runs with no origin, no network and no forms. It does not show changes that the tab has not published yet. Reload it on the `file` event. The extension's frame can display only addresses of the instance (`frame-src 'self'`).

The frame lacks `allow-forms`, so a form's `submit` event never fires. Keep `<form>` for semantics, and react to the button click and to Enter.

## Protocol (version 1)

The frame and the parent window exchange `postMessage` messages of the form `{ "lightness": 1, "type": …, … }`. The host listens only to frames it created (`event.source`) that have an opaque origin (`"null"`).

| Direction | Type | Content |
| --- | --- | --- |
| frame to host | `hello` | `{ sdk }`. The host replies with `welcome`. |
| host to frame | `welcome` | `{ context: { extension, version, sdk, capabilities, mode, interaction?, panel?, renderer?, viewer? } }`, where `viewer` is `{ id, title, path }` |
| frame to host | `request` | `{ id, method, params }`, where `method` is `files.read`, `files.list`, `files.write`, `files.readBytes` (returns base64), `files.preview`, `conversation.read`, `interaction.answer` or `interaction.cancel` |
| host to frame | `response` | `{ id, ok, result }` or `{ id, ok: false, error: { code, message } }` |
| host to frame | `call` | `{ id, method, params }`, where the method is `tool { name, arguments }`, `compaction { request }`, `action { id }` or `menu { id }` |
| frame to host | `result` | `{ id, ok, result }` or `{ id, ok: false, error }` |
| host to frame | `event` | `{ name: "interaction", data }` when the request changes |
| host to frame | `event` | `{ name: "theme", data }` when the theme changes, with `"light"` or `"dark"` |
| host to frame | `event` | `{ name: "file", data: { path } }` when a viewer's file changes or a revision is published |
| host to frame | `event` | `{ name: "files" }` when a revision is published, for the panels of an extension that has `files.read` |
| frame to host | `ready` | the content is rendered |
| frame to host | `resize` | `{ height }`, clamped by the host between 32 and 1200 pixels, ignored for a viewer |

A request frame can answer only the request it displays, and only while that request is pending.
