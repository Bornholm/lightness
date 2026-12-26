# Remote MCP servers

An MCP server is another source of server tools, next to [plugins](plugins.md). Its tools enter the same catalog. The same policies, audit log and confirmations apply to them.

The browser never talks to an MCP server. The `lightness` server holds the client, the secrets and the log.

- [For the administrator](#for-the-administrator)
- [For the user](#for-the-user)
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
| "Authentification" | "Aucune", "En-têtes fixes", "Clé personnelle" or "Compte OAuth personnel". See [Authentication](#authentication). |
| "Secret" | For "En-têtes fixes" only. Typed here, or given in "Secret (référence)" as `env:NAME` or `file:/path`. |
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

The argument disappears from the schema shown to the model, and `lightness` sets it on every call. The model cannot aim at another workspace. An imposed argument must be a property of the input schema, and it cannot use `{{secret}}` or `{{user.key}}`.

`lightness` converts the value to the type the property declares. A string, an integer, a number and a boolean can be imposed. An object or an array cannot. A fixed value that does not fit the type is refused when you approve the tool.

### Authentication

| Mode | What the MCP server receives |
|---|---|
| "Aucune" (`none`) | No credentials. For a public or test server. |
| "En-têtes fixes" (`static`) | Fixed headers, including a secret, typed or read from a reference. For an API key shared by the instance. |
| "Clé personnelle" (`user_key`) | The key each user saved in "Mes connexions", in the header you chose. |
| "Compte OAuth personnel" (`oauth_user`) | The OAuth access token of the account each user linked in "Mes connexions", as `Authorization: Bearer`. |

The two personal modes need `LIGHTNESS_TOKEN_ENCRYPTION_KEY_REF`. Without it the page refuses them and says why. See [Personal credentials](#personal-credentials).

#### Fixed headers

With "En-têtes fixes" and no header that uses `{{secret}}`, `lightness` sends `Authorization: Bearer {{secret}}`. To send the key another way, write the header yourself.

```
X-Api-Key: {{secret}}
```

The secret is read when a request leaves. It never appears in a page, a flash message, the audit log, the logs or an error message. An error that would contain it shows `[secret]` instead.

#### Personal key

Each user gives their own key, for example an API key created in their profile on the remote service. With no header that uses `{{user.key}}`, `lightness` sends `Authorization: Bearer {{user.key}}`. To send the key another way, write the header yourself.

```
X-Api-Key: {{user.key}}
```

`{{user.key}}` is valid in this mode only, and `{{secret}}` is refused in it. "Clé personnelle" holds two optional fields shown to users. "Texte d'aide" is a sentence of 300 characters at most. "Adresse où obtenir la clé" is an `https://` link to the page where they create one.

#### Personal OAuth account

Each user links their own account through the authorization code flow with PKCE (`S256`). "Compte OAuth personnel" holds the client.

| Field | Value |
|---|---|
| "Endpoint d'autorisation" | Where the browser goes to authorize, for example `https://auth.exemple.fr/authorize`. |
| "Endpoint de jeton" | Where `lightness` exchanges the code and renews the token. |
| "Identifiant du client" | The `client_id` registered at the authorization server. |
| "Secret du client" | Typed here, or given in "Secret du client (référence)" as `env:NAME` or `file:/path`. Empty for a public client. |
| "Scopes" | Separated by spaces. |

There is no discovery of metadata. You copy the endpoints from the documentation of the authorization server.

Register `<base URL>/mcp/<id>/callback` as the return address of the client, for example `https://lightness.exemple.fr/mcp/forge/callback`. `lightness` builds it from `LIGHTNESS_BASE_URL`, never from the request. The authorization request and the code exchange carry the URL of the MCP server as `resource` (RFC 8707), so the token is meant for that server. `lightness` asks for no `offline_access` scope. Add it to "Scopes" if your server needs it to issue a refresh token.

The mode sets `Authorization` itself. A header named `Authorization` is refused, the other headers are sent as written.

The mode `assertion` (a JWT signed by `lightness`) is not available.

#### Changing a personal server

Changing the URL, the mode, or the endpoints and the client of the OAuth mode deletes the keys and the tokens every user saved for the server. They were given for another destination. Deleting the server deletes them too.

#### "Actualiser" on a personal server

"Actualiser" lists the tools with your own key or your own linked account. The card of the server says whether you have one, with a link to "Mes connexions". Without it, "Actualiser" fails and asks you to connect first. The tools you approve are the same for everyone, whatever the key of each user lets them see.

### Header templates

Header values and imposed arguments accept variables from a closed list, without logic.

| Variable | Value |
|---|---|
| `{{user.id}}` | Internal ID of the user. |
| `{{user.email}}` | Email address of the user. |
| `{{user.name}}` | Display name of the user. |
| `{{user.role}}` | Role of the user. |
| `{{workspace.id}}` | ID of the workspace, imposed arguments only. |
| `{{workspace.name}}` | Name of the workspace, imposed arguments only. |
| `{{call.id}}` | Correlation ID of the call, also in the audit log. |
| `{{secret}}` | The secret of the server, headers only, "En-têtes fixes" only. |
| `{{user.key}}` | The key of the user, headers only, "Clé personnelle" only. |

An unknown variable makes the declaration fail. A header cannot name the workspace, because "Actualiser" and a connection test run outside any workspace. Bind the workspace to an imposed argument instead. A value with a line break or a character outside printable ASCII is percent-encoded before it is sent. A secret or a personal key with such a character is refused.

An identity header is not signed. It only means something if the MCP server trusts the caller another way, for example through the secret of the `static` mode.

The card of each server lists the identity data and the personal credential it receives ("Données d'identité transmises").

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

The audit log records `tool.invoke` for the calls of the agent and `tool.shell` for the calls of the shell, with the correlation ID. The changes of the catalog are `mcp.server.save`, `mcp.server.toggle`, `mcp.server.delete`, `mcp.server.refresh`, `mcp.tool.approve` and `mcp.tool.suspend`. The actions of users on their credentials are `mcp.credential.save`, `mcp.credential.delete`, `mcp.credential.test`, `mcp.credential.link` and `mcp.credential.unlink`, with the server as target and never the credential.

## For the user

### Personal connections

Some servers act on your behalf with your own credential. "Mes connexions" (`/connections`), on the account page and in the side navigation, lists the servers that ask for one and whose tools you are allowed. Each card says what the server receives and whether you are connected.

For a server in "Clé personnelle" mode, the steps are these.

1. Get a key from the service, through "Obtenir une clé" when the administrator gave the address.
2. Paste it in "Clé personnelle" and click "Enregistrer la clé". The field stays empty afterwards: the key never comes back to the page.
3. Click "Tester". `lightness` lists the tools of the server with your key and says whether the server accepted it.

"Remplacer la clé" saves a new one. "Retirer la clé" deletes it.

For a server in "Compte OAuth personnel" mode, the steps are these.

1. Click "Relier mon compte". The browser goes to the authorization server of the service.
2. Sign in there and accept. The browser comes back to "Mes connexions" with "Compte relié".
3. Click "Tester" if you want to check it.

`lightness` renews the token before it expires. When the authorization server gives no lifetime, `lightness` renews the token after one hour. An outage of the authorization server (HTTP 429 or 5xx) makes the call fail and keeps the account linked. Only a refusal (HTTP 400, 401 or 403) asks you to link again. "Délier le compte" deletes the tokens. "Relier de nouveau" replaces them.

A removed key or an unlinked account is no longer sent from the next call on. The tokens stay at the authorization server until they expire. Revoke the access there too if the service offers it.

### Without a connection

When a server waits for your connection, its tools are left out for you.

- The agent is not offered its tools.
- The command of the server in the shell fails, exit code 1, with `no personal key for the MCP server "…" (reauth_required). Enter it on the page "Mes connexions" (/connections).` on the standard error, or `no linked account …` for an OAuth server.
- The workspace shows a notice, "Les outils du serveur « … » attendent votre connexion personnelle.", with a link to "Mes connexions".

When the server refuses your key or your token (HTTP 401 or 403), or when the account can no longer be renewed, the call fails with the error `reauth_required`. Nothing else is tried in your place: no other key, no shared secret. The agent gets the message and tells you. Save a new key, or link the account again.

### What the remote server receives

| Mode | Received for each request |
|---|---|
| "Clé personnelle" | Your key, in the header the administrator chose, `Authorization: Bearer …` by default. |
| "Compte OAuth personnel" | The access token of your account, as `Authorization: Bearer …`. |

The server also receives the arguments of each call, and the identity headers the administrator configured. It never receives your session cookie or your sign-in token of `lightness`. A call made for you always carries your credential, never the one of another user, including in a script of the shell.

### Personal credentials

Keys and tokens are sealed with AES-GCM under the key of `LIGHTNESS_TOKEN_ENCRYPTION_KEY_REF` before they are stored. They never appear in a page, an API response, a flash message, the audit log, the logs or an error message. A message about a refused key names the server, never the key.

## For the operator

### Network guard

The URL of a server comes from the administration pages. Every connection to an MCP server therefore goes through the same guard as [personal storage locations](operations.md#network-guard).

- The host name is resolved when the connection opens, and every resolved address must be public.
- The connection goes to the checked address, never through a proxy.
- HTTPS only.
- A redirect is followed only within the same origin.

`LIGHTNESS_MCP_ALLOWED_HOSTS` admits precise internal hosts, compared without case and without port. An entry exempts the host from every address check, on every port. Keep the list short.

```sh
export LIGHTNESS_MCP_ALLOWED_HOSTS=amx.interne.exemple.fr,10.0.4.12
```

A host in this list skips the address check. It is also the only kind of host that may use `http://`. A URL with `http://` to another host is refused when it is saved.

The endpoints of the "Compte OAuth personnel" mode follow the same rules. The token endpoint is called through the guard. The authorization endpoint is opened by the browser, and must still be `https://`, or `http://` on an admitted host.

### Secrets

The administrator types the secret, which the server stores encrypted (see [Secrets typed in a form](operations.md#secrets-typed-in-a-form)), or gives a reference, `env:NAME` or `file:/path`. For a reference, you provision the secret on the host (see [Secret references](operations.md#secret-references)), and a secret changed there is used from the next call.

The personal modes need the encryption key of `LIGHTNESS_TOKEN_ENCRYPTION_KEY_REF`, the same as for LLM accounts and personal storage locations. Changing this key makes the saved keys and tokens unreadable. Users then get `reauth_required` and save them again. The state of an OAuth link in progress lives in memory, for 10 minutes. With several instances behind a load balancer, the return of the browser must reach the instance that started the link.

## For the author of an MCP server

`lightness` is a client of the Streamable HTTP transport, through the official Go SDK.

- It only sends `initialize`, `notifications/initialized`, `tools/list` and `tools/call`. Resources, prompts, sampling and elicitation are not used.
- It opens no standalone SSE stream and keeps no session: each operation opens a connection, and closes it with `DELETE` when the server gave a session ID. A stateless server is the simplest fit.
- It may first try the `server/discover` method of the 2026-07-28 revision, and falls back to `initialize` when the server answers with an error.
- It announces itself as `lightness` with its version, and declares no client capability.
- It sends the headers the administrator configured on every request. In the personal modes, these include the key or the OAuth access token of the user the call is for. It never forwards the session cookie or the sign-in token.
- It treats HTTP 401 and 403 as a refused credential. In a personal mode the user is asked to give a new one. It does not read `WWW-Authenticate` and does not discover an authorization server.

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
   | "Secret (référence)" | `env:AMX_API_KEY` |
   | "En-têtes" | empty, so `Authorization: Bearer {{secret}}` is sent |

4. Click "Actualiser", then approve each tool with "Lecture".

5. In the policy of a role, allow `amx.search`, `amx.fetch_sections` and `amx.list_collections` in `server_tools_shell`, and in `server_tools_agent` if the agent should also call them as tools. Allow `grep` and the other commands you need in `shell_commands`.

The terminal and the agent can then run the following.

```sh
amx search --query "installation hors ligne" --limit 5 | grep '"title"'
amx fetch_sections --help
```

`amx search --help` prints the options of the tool, built from its schema.

### One key per user

With one shared key, everyone sees the collections of that key. To let amx decide per person, give each user their own key.

1. In amx, create one key per person, with the collections that person may read, and hand it over to them.

   ```sh
   amx keys create --name "lightness alice" --collection col_…
   ```

2. Set `LIGHTNESS_TOKEN_ENCRYPTION_KEY_REF` on the host of `lightness` if it is not set yet.

3. In `/admin/mcp`, declare the server with "Clé personnelle".

   | Field | Value |
   |---|---|
   | "Identifiant" | `amx` |
   | "URL" | `https://amx.interne.exemple.fr/mcp` |
   | "Authentification" | "Clé personnelle" |
   | "En-têtes" | empty, so `Authorization: Bearer {{user.key}}` is sent |
   | "Texte d'aide" | `Demandez votre clé à l'équipe documentation.` |

4. Save your own key in "Mes connexions", then click "Actualiser" and approve the tools as above.

5. Each user saves their key in "Mes connexions". `amx search` in their terminal then sees their collections, and only theirs. A user without a key gets the error that names "Mes connexions".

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
