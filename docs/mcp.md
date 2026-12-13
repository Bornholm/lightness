# Remote MCP servers

An MCP server is another source of server tools, next to [plugins](plugins.md). Its tools enter the same catalog. The same policies, audit log and confirmations apply to them.

The browser never talks to an MCP server. The `lightness` server holds the client, the secrets and the log.

- [For the administrator](#for-the-administrator)
- [For the operator](#for-the-operator)
- [For the author of an MCP server](#for-the-author-of-an-mcp-server)
- [Example with amx](#example-with-amx)

## For the administrator

### Declare a server

Open `/admin/mcp` ("Serveurs MCP") and fill in "Nouveau serveur".

| Field | Effect |
|---|---|
| "Identifiant" | Lowercase letters, digits and `-`, 32 characters at most, starting with a letter. It prefixes the tools (`amx.search`) and names the shell command (`amx`). It cannot change later. |
| "Libellé" | The name shown to users, in the confirmation of a call for example. |
| "URL" | The MCP endpoint, for example `https://amx.exemple.fr/mcp`. |
| "Authentification" | "Aucune" or "En-têtes fixes". See [Authentication](#authentication). |
| "Référence du secret" | `env:NAME` or `file:/path`, for "En-têtes fixes" only. |
| "En-têtes" | One `Name: value` line per header. |
| "Serveur activé" | A disabled server offers no tool and receives no call. |

The identifier is refused when it is already taken by a plugin, by a namespace of plugin tools, or by a command of the shell (`grep`, `echo`, `cat`, and the others).

The server is not contacted when you save it. Click "Actualiser" to list its tools.

### Approve and classify tools

"Actualiser" calls `tools/list` and records a snapshot of each tool: its name, its description, its input schema and a fingerprint of the three. A tool has one of these states.

| State | Meaning |
|---|---|
| "Approuvé" | You approved this definition. The tool can be offered. |
| "Suspendu : nouveau" | Never approved. |
| "Suspendu : définition modifiée" | The server changed the description or the schema since your approval. |
| "Retiré par le serveur" | The last listing did not contain it. |
| "Refusé" | The name or the schema cannot be used. The reason is shown. |

A suspended tool is neither offered to the agent nor callable, even when a policy allows it. A changed tool shows "Version approuvée" next to "Version proposée", so you see what the server changed. A remote server therefore cannot rewrite a description after the fact to steer the agent.

To approve a tool, choose its effect.

| Effect | Behavior |
|---|---|
| "Lecture" (`read`) | Runs without confirmation. Can be exposed to the shell. |
| "Transmission" (`transmit`) | The user confirms each call. |
| "Modification" (`modify_external`) | The user confirms each call. |
| "Non classé" | Same as `modify_external`. |

The MCP annotations of the tool (`readOnlyHint`, `destructiveHint`) only prefill this choice. The approved destination is the origin of the server, and the confirmation names it.

"Suspendre" withdraws the approval. "Actualiser" never approves anything.

### Imposed arguments

"Arguments imposés" binds an argument of the tool to a value, one `argument = value` line per argument.

```
workspace_id = {{workspace.id}}
```

The argument disappears from the schema shown to the model, and `lightness` sets it on every call. The model cannot aim at another workspace. An imposed argument must be a property of the input schema, and it cannot use `{{secret}}`.

### Authentication

| Mode | What the MCP server receives |
|---|---|
| "Aucune" (`none`) | No credentials. For a public or test server. |
| "En-têtes fixes" (`static`) | Fixed headers, including a secret read from a reference. For an API key shared by the instance. |

With "En-têtes fixes" and no header that uses `{{secret}}`, `lightness` sends `Authorization: Bearer {{secret}}`. To send the key another way, write the header yourself.

```
X-Api-Key: {{secret}}
```

The secret is read when a request leaves. It never appears in a page, a flash message, the audit log, the logs or an error message. An error that would contain it shows `[secret]` instead.

The modes `assertion` (a JWT signed by `lightness`) and `oauth_user` (the user's own token) are planned. The page does not offer them yet.

### Header templates

Header values and imposed arguments accept variables from a closed list, without logic.

| Variable | Value |
|---|---|
| `{{user.id}}` | Internal ID of the user. |
| `{{user.email}}` | Email address of the user. |
| `{{user.name}}` | Display name of the user. |
| `{{user.role}}` | Role of the user. |
| `{{workspace.id}}` | ID of the workspace. |
| `{{workspace.name}}` | Name of the workspace. |
| `{{call.id}}` | Correlation ID of the call, also in the audit log. |
| `{{secret}}` | The secret of the reference, headers only. |

An unknown variable makes the declaration fail. A value with a line break or a character outside printable ASCII is percent-encoded before it is sent. A secret with such a character is refused.

An identity header is not signed. It only means something if the MCP server trusts the caller another way, for example through the secret of the `static` mode.

The card of each server lists the identity data it receives ("Données d'identité transmises").

Some headers are refused because the transport sets them or because they would let a header speak for the protocol: `Host`, `Cookie`, `Content-Type`, `Accept`, `Mcp-Session-Id`, `Mcp-Protocol-Version`, the `Proxy-` and `Sec-` headers, and the hop-by-hop headers.

### Allow the tools

A tool ID is `<server>.<tool>`, for example `amx.search`. Policies grant them in two families of `/admin/policies`.

- `server_tools_agent` offers the tool to the agent, as a tool call.
- `server_tools_shell` makes it a command of the shell, for the agent and for the terminal.

Only tools classified "Lecture" can run in the shell. A script cannot wait for a confirmation. A tool with another effect stays a tool of the agent, even if `server_tools_shell` lists it.

The right is checked on each call, against the policy published at that moment.

### Tools in the shell

A server tool allowed in the shell becomes a command. The command is the server ID, and the tool is its first argument.

```sh
amx search --query "installation hors ligne" | grep title
amx search --help
amx --help
```

The arguments come from the input schema of the tool.

| Syntax | Use |
|---|---|
| `--name value` or `--name=value` | A string, a number or an integer. `--collection-ids` and `--collection_ids` are the same option. |
| `--name` | A boolean set to true. `--name=false` sets it to false. |
| `--name a --name b` | An array, one option per item. |
| `--name '{"a":1}'` | An object, in JSON. |
| `--json '{...}'` | All the arguments as one JSON object. Options that follow it replace its keys. |
| `-` as a value | Reads the standard input, for one option at most. |

`--help` is built from the description and the schema of the tool.

The result goes to the standard output: the text of the tool, or its structured content as indented JSON. A binary result goes to the standard output too, for a redirection such as `amx get_logo > logo.png`. The redirection goes through the write-after-read guard like any other write of the shell.

On error, the message goes to the standard error. The exit code is 1 when the tool failed, 2 for a usage error, and 126 when the call is refused.

A few behaviors to know.

- The time of a call counts in the time of the script (`script_timeout_ms`).
- The limit `shell_tool_calls`, 20 by default, bounds the calls of server tools per script. It is set with the other execution limits of a policy ("Appels d'outils serveur par script").
- The command receives the standard input of the script. Inside a `while read` loop, it would consume the lines of the loop: give it another input, for example `< empty.txt`.
- A command name already taken by the shell is never shadowed. Such a server gets no command.
- Plugin tools without an external effect, for example `documents.render_pdf`, are exposed the same way: `documents render_pdf --markdown - < notes.md > notes.pdf`.

### Calls, results and failures

A call of the agent goes through the same path as a plugin tool.

- The arguments are checked against the approved schema before anything leaves.
- Text and the text of embedded resources become the result. A resource link is named with its address. Structured content is used when there is no text.
- Image, audio and binary resources become produced files, offered for saving in the conversation.
- `isError` becomes an error of the tool, with the text of the server.
- A call is bounded to 8 MiB of response and 30 s.
- "Stop" cancels the HTTP request. A call with an external effect that got no answer gets "État de l'action externe inconnu" and is never sent again.

The audit log records `tool.invoke` for the calls of the agent and `tool.shell` for the calls of the shell, with the correlation ID. The changes of the catalog are `mcp.server.save`, `mcp.server.toggle`, `mcp.server.delete`, `mcp.server.refresh`, `mcp.tool.approve` and `mcp.tool.suspend`.

## For the operator

### Network guard

The URL of a server comes from the administration pages. Every connection to an MCP server therefore goes through the same guard as [personal storage locations](operations.md#network-guard).

- The host name is resolved when the connection opens, and every resolved address must be public.
- The connection goes to the checked address, never through a proxy.
- HTTPS only.
- A redirect is followed only within the same origin.

`LIGHTNESS_MCP_ALLOWED_HOSTS` admits precise internal hosts, compared without case and without port.

```sh
export LIGHTNESS_MCP_ALLOWED_HOSTS=amx.interne.exemple.fr,10.0.4.12
```

A host in this list skips the address check. It is also the only kind of host that may use `http://`. A URL with `http://` to another host is refused when it is saved.

### Secrets

The administrator types a reference, `env:NAME` or `file:/path`, never the secret itself. You provision the secret on the host, as for the other secret references (see [Secret references](operations.md#secret-references)). A secret changed on the host is used from the next call.

## For the author of an MCP server

`lightness` is a client of the Streamable HTTP transport, through the official Go SDK.

- It only sends `initialize`, `notifications/initialized`, `tools/list` and `tools/call`. Resources, prompts, sampling and elicitation are not used.
- It opens no standalone SSE stream and keeps no session: each operation opens a connection, and closes it with `DELETE` when the server gave a session ID. A stateless server is the simplest fit.
- It may first try the `server/discover` method of the 2026-07-28 revision, and falls back to `initialize` when the server answers with an error.
- It announces itself as `lightness` with its version, and declares no client capability.
- It sends the headers the administrator configured on every request. Nothing else identifies the user. It never forwards the session cookie or the sign-in token.

What it expects from the server.

- Tool names made of letters, digits, `_` and `-`, 64 characters at most. Other tools are listed as refused.
- An input schema of type `object`, without external `$ref`. The arguments of a call are validated against it.
- 500 tools at most per listing.
- A response of 8 MiB at most within 30 s.
- A stable description and schema. Any change suspends the tool until an administrator approves it again.
- `readOnlyHint` on tools without side effects, and `destructiveHint` when it applies. They only prefill the classification.
- Errors of a tool as `isError` with a short text. That text reaches the agent or the standard error of the shell.
- Structured content (`structuredContent`) when the result is data. The shell prints it as JSON, ready for `grep` or `jq`-like tools.

## Example with amx

[amx](https://github.com/bornholm/amx) shares collections of documents. Its `/mcp` endpoint is stateless and takes an API key as a bearer token. Its tools are `list_collections`, `list_documents`, `search`, `fetch_sections` and `get_original`, all annotated read-only.

1. In amx, create a key for the shared collections.

   ```sh
   amx keys create --name "lightness" --collection col_…
   ```

2. On the host of `lightness`, provision the key, and admit the host if it is internal.

   ```sh
   export AMX_API_KEY=amx_…
   export LIGHTNESS_MCP_ALLOWED_HOSTS=amx.interne.exemple.fr
   ```

3. In `/admin/mcp`, add the server.

   | Field | Value |
   |---|---|
   | "Identifiant" | `amx` |
   | "Libellé" | `Base documentaire` |
   | "URL" | `https://amx.interne.exemple.fr/mcp` |
   | "Authentification" | "En-têtes fixes" |
   | "Référence du secret" | `env:AMX_API_KEY` |
   | "En-têtes" | empty, so `Authorization: Bearer {{secret}}` is sent |

4. Click "Actualiser", then approve each tool with "Lecture".

5. In the policy of a role, allow `amx.search`, `amx.fetch_sections` and `amx.list_collections` in `server_tools_shell`, and in `server_tools_agent` if the agent should also call them as tools. Allow `grep` and the other commands you need in `shell_commands`.

The terminal and the agent can then run the following.

```sh
amx search --query "installation hors ligne" --limit 5 | grep '"title"'
amx fetch_sections --help
```

`amx search --help` prints the options of the tool, built from its schema.

```
Usage: amx search [options]

Recherche hybride (plein texte et, si configuré, sémantique) dans les collections autorisées. …

Options:
  --query <string>           (required) texte recherché
  --collection_ids <string>  (repeat for each value) collections où chercher ; toutes les collections autorisées si absent
  --cursor <string>          curseur next_cursor d'une réponse précédente
  --limit <integer>          nombre maximal d'éléments (défaut 20, maximum 100)
  --json <object>            every argument as one JSON object
  --help                     show this help

A value of "-" reads the standard input.
```
